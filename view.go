package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

var (
	titleStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("#BEE4CF")).Background(lipgloss.Color("#294538")).Bold(true)
	activeTitle = titleStyle.Background(lipgloss.Color("#416C55")).Foreground(lipgloss.Color("#F0FAF3"))
	cursorStyle = lipgloss.NewStyle().Background(lipgloss.Color("#2F4D40")).Foreground(lipgloss.Color("#F0FAF3"))
	selectStyle = lipgloss.NewStyle().Background(lipgloss.Color("#394B69"))
	reviewStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#F3CB7C"))
	mutedStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("#A0B7AA"))
	insertStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#91DA9C"))
	deleteStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#F2A3A0"))
)

type panelArea struct {
	pane                string
	x, y, width, height int
}

const (
	panelTabWidth = 11
	editorButton  = " e 编辑器 "
)

func (v *viewer) layout() []panelArea {
	var open []string
	for _, pane := range v.visiblePanels() {
		if !v.folded[pane] {
			open = append(open, pane)
		}
	}
	const top = 2
	body := max(0, v.height-top-2)
	if v.zoomPane != "" {
		return []panelArea{{v.zoomPane, 0, top, v.width, body}}
	}
	if v.width >= 112 || len(open) < 2 || v.folded[diffPane] {
		return v.columns(open, top, body)
	}
	navHeight := (body + 1) / 2
	areas := v.columns(open[:len(open)-1], top, navHeight)
	return append(areas, panelArea{diffPane, 0, top + navHeight, v.width, body - navHeight})
}

func (v *viewer) columns(ids []string, top, height int) []panelArea {
	areas := make([]panelArea, len(ids))
	weights, fixed, total := make([]int, len(ids)), 0, 0
	for i, pane := range ids {
		areas[i] = panelArea{pane: pane, y: top, height: height}
		if pane == sourcePane && len(ids) > 1 {
			areas[i].width = 21
		} else {
			weights[i] = 3
			if pane == diffPane {
				weights[i] = 4
			}
			total += weights[i]
		}
		fixed += areas[i].width
	}
	left, x := max(0, v.width-fixed), 0
	for i := range areas {
		if weights[i] > 0 {
			width := left * weights[i] / total
			areas[i].width = width
			left, total = left-width, total-weights[i]
		}
		areas[i].x = x
		areas[i].width = min(areas[i].width, max(0, v.width-x))
		x += areas[i].width
	}
	if len(areas) > 0 {
		areas[len(areas)-1].width += max(0, v.width-x)
	}
	return areas
}

func (v *viewer) resizeInputs() {
	for _, area := range v.layout() {
		width := max(1, area.width-7)
		switch area.pane {
		case historyPane:
			v.search.Width = width
		case filesPane:
			v.fileSearch.Width = width
		}
	}
	v.locationInput.SetWidth(max(1, min(68, v.width-8)))
	v.locationInput.SetHeight(max(1, min(7, v.height-8)))
	v.reviewInput.SetWidth(max(1, min(68, v.width-8)))
	v.reviewInput.SetHeight(max(1, min(7, v.height-9)))
	v.reflowDiff()
}

func panelEdges(pane string) (top, bottom int) {
	switch pane {
	case sourcePane:
		return 2, 0
	case historyPane:
		return 2, 2
	case filesPane:
		return 4, 0
	default:
		return 3, 1
	}
}

func (v *viewer) rowCapacity(pane string) int {
	top, bottom := panelEdges(pane)
	for _, area := range v.layout() {
		if area.pane == pane {
			return max(0, area.height-top-bottom)
		}
	}
	return 0
}

func scrollStart(cursor, count, capacity int) int {
	return min(max(0, cursor-capacity+1), max(0, count-capacity))
}

func plain(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
}

func fit(text string, width int) string {
	if width <= 0 {
		return ""
	}
	text = ansi.Truncate(text, width, "…")
	return text + strings.Repeat(" ", max(0, width-lipgloss.Width(text)))
}

func (v *viewer) View() string {
	if v.width < 44 || v.height < 12 {
		return "请放大终端窗口。q 退出。"
	}
	rows := make([]string, v.height)
	history, local := " 提交记录 ", " 本地修改 "
	if v.localMode {
		local += "●"
	} else {
		history += "●"
	}
	header := fit(" maid-svn", 16) + fit(history, 12) + fit(local, 15) +
		fit(" ? 帮助", 9) + fit(" F4 问题", 12) + plain(v.workspace)
	rows[0] = titleStyle.Render(fit(header, v.width))
	rows[1] = v.panelTabs()
	areas := v.layout()
	if len(areas) == 0 {
		rows[2] = mutedStyle.Render(fit(" 按 1–4 选面板，再按 + 展开", v.width))
	}
	for _, area := range areas {
		if area.width <= 0 || area.height <= 0 {
			continue
		}
		width := area.width
		separator := ""
		if area.x+area.width < v.width {
			width--
			separator = mutedStyle.Render("│")
		}
		lines := v.panelView(area, width)
		for row, text := range lines {
			at := area.y + row
			rows[at] += strings.Repeat(" ", max(0, area.x-lipgloss.Width(rows[at]))) + fit(text, width) + separator
		}
	}
	rows[v.height-2] = mutedStyle.Render(fit(v.statusLine(), v.width))
	rows[v.height-1] = titleStyle.Render(fit(" / 筛选  T 树/列表  c 提交  r 刷新  e 编辑  z 最大化  ? 帮助  q 退出", v.width))
	if v.modal != "" {
		rows = v.modalView(rows)
	}
	return strings.Join(rows, "\n")
}

func (v *viewer) panelTabs() string {
	var tabs strings.Builder
	for i, pane := range panelOrder {
		mark, style := "▾", mutedStyle
		if v.folded[pane] || pane == historyPane && v.localMode {
			mark = "▸"
		}
		if v.zoomPane == pane {
			mark = "◆"
		}
		if v.focus == pane {
			style = activeTitle
		}
		tabs.WriteString(style.Render(fit(fmt.Sprintf(" %d %s %s", i+1, mark, panelNames[pane]), panelTabWidth)))
	}
	hint := " + 展开  - 折叠  z 最大化"
	if v.zoomPane != "" {
		hint = " z 恢复布局"
	}
	tabs.WriteString(mutedStyle.Render(hint))
	return fit(tabs.String(), v.width)
}

func (v *viewer) statusLine() string {
	count, problems := fmt.Sprintf("%d 条提交", len(v.commits)), 0
	if len(filterTerms(v.search.Value())) != 0 {
		count = fmt.Sprintf("%d / %d 条提交", len(v.commitRows), len(v.commits))
	}
	for _, entries := range v.issues {
		problems += len(entries)
	}
	text := fmt.Sprintf(" %d/%d 个来源 · %s · 已选 %d 条 · %d 个问题",
		len(v.sortedSources(true)), len(v.sources), count, len(v.chosen), problems)
	switch {
	case v.scanning:
		return text + " · 正在查找工作副本…"
	case v.editorBusy:
		return text + " · 正在打开编辑器…"
	case v.logBusy:
		return text + " · 正在读取日志…"
	case v.localBusy:
		return text + " · 正在读取本地修改…"
	}
	return text
}

func (v *viewer) panelView(area panelArea, width int) []string {
	lines := make([]string, area.height)
	style := titleStyle
	if v.focus == area.pane {
		style = activeTitle
	}
	index := 0
	for i, id := range panelOrder {
		if id == area.pane {
			index = i
			break
		}
	}
	label := panelNames[area.pane]
	if area.pane == filesPane {
		if v.listView {
			label += " · 列表"
		} else {
			label += " · 树形"
		}
	}
	if v.zoomPane == area.pane {
		label += " · 最大化"
	}
	lines[0] = style.Render(fit(fmt.Sprintf(" %d ▾ %s", index+1, label), width))
	put := func(row int, text string) {
		if row < len(lines) {
			lines[row] = text
		}
	}
	top, bottom := panelEdges(area.pane)
	capacity := max(0, area.height-top-bottom)
	styledRow := func(row int, selected bool, text string) {
		if selected && v.focus == area.pane {
			text = cursorStyle.Render(fit(text, width))
		}
		put(row, text)
	}
	switch area.pane {
	case sourcePane:
		all := "全选"
		if len(v.sortedSources(true)) > 0 {
			all = "清空"
		}
		put(1, mutedStyle.Render(fit(" 添加", 7)+fit(all, 7)+" 移除"))
		start := scrollStart(v.sourceCursor, len(v.sourceRows), capacity)
		for i := start; i < min(len(v.sourceRows), start+capacity); i++ {
			id := v.sourceRows[i]
			mark := "☑"
			if v.disabled[id] {
				mark = "☐"
			}
			styledRow(top+i-start, i == v.sourceCursor, " "+mark+" "+plain(v.sources[id].name))
		}
	case historyPane:
		put(1, v.search.View())
		start := scrollStart(v.commitCursor, len(v.commitRows), capacity)
		for i := start; i < min(len(v.commitRows), start+capacity); i++ {
			item := v.commits[v.commitRows[i]]
			mark := "☐"
			if v.chosen[item.id] {
				mark = "☑"
			}
			message := strings.Join(strings.Fields(item.message), " ")
			if message == "" {
				message = "无提交说明"
			}
			styledRow(top+i-start, i == v.commitCursor, fmt.Sprintf(" %s r%-6d %s", mark, item.revision, plain(message)))
		}
		if area.height >= 4 {
			info := " 空格多选 · Shift+↑ / ↓ 连选"
			if selected, ok := v.commits[rowKey(v.commitRows, v.commitCursor)]; ok {
				stamp := selected.date
				if parsed, err := time.Parse(time.RFC3339Nano, stamp); err == nil {
					stamp = parsed.Local().Format("2006-01-02 15:04")
				}
				info = " " + plain(strings.Join([]string{stamp, selected.author, v.sourceNames(selected.sources)}, " · "))
			}
			more := " 加载更早 Ctrl+L"
			if v.logBusy {
				more = " 正在读取提交…"
			}
			put(area.height-2, mutedStyle.Render(info))
			put(area.height-1, mutedStyle.Render(more))
		}
	case filesPane:
		toggle := " T 切列表"
		if v.listView {
			toggle = " T 切树形"
		}
		if v.localMode {
			unversioned := " 含未版本化"
			if v.unversioned {
				unversioned = " 隐藏未版本化"
			}
			toggle = fit(toggle, 12) + unversioned
		}
		put(1, mutedStyle.Render(toggle))
		put(2, v.fileSearch.View())
		total := v.visibleFileCount()
		put(3, mutedStyle.Render(fmt.Sprintf(" %d / %d 项变更", total, len(v.files))))
		start := scrollStart(v.fileCursor, len(v.fileRows), capacity)
		for i := start; i < min(len(v.fileRows), start+capacity); i++ {
			row := v.fileRows[i]
			text := strings.Repeat(" ", 1+2*min(row.depth, max(0, width/8)))
			if row.folder != "" {
				mark := "▸ "
				if row.expanded {
					mark = "▾ "
				}
				text += mark + plain(row.name)
			} else {
				file := v.files[row.key]
				mark := changeMarks[file.status]
				if mark == "" {
					mark = file.status
				}
				name := plain(row.name)
				if v.listView {
					switch file.kind {
					case "dir":
						name = "▣ " + name + "/"
					case "file":
						name = "· " + name
					default:
						name = "? " + name
					}
				}
				text += mark + " " + name
				if v.listView && width >= 24 {
					nameWidth := max(10, width*3/5)
					text = fit(text, nameWidth) + plain(file.source.name+"/"+file.display)
				}
			}
			styledRow(top+i-start, i == v.fileCursor, text)
		}
	case diffPane:
		v.drawDiff(put, width, capacity)
		if area.height >= 4 {
			put(area.height-1, mutedStyle.Render(v.diffNavigation()))
		}
	}
	return lines
}

func (v *viewer) visibleFileCount() int {
	count := 0
	terms := filterTerms(v.fileSearch.Value())
	for _, file := range v.files {
		if matchesTerms(terms, file.path+" "+file.display+" "+file.source.name+" "+file.status) {
			count++
		}
	}
	return count
}

type shownRow struct {
	label, section string
	pair, raw      diffPair
	hunk           bool
	origin         int
	continued      bool
}

const splitCodePrefix = 7
const inlineCodePrefix = splitCodePrefix + 2
const reviewFlag = "⚑"

func splitDiffWidths(width int) (int, int) {
	left := (width - 1) / 2
	return left, width - 1 - left
}

func buildDiffRows(view diffView, width int, inline, wrap bool) []shownRow {
	var rows []shownRow
	origin := 0
	leftWidth, rightWidth := splitDiffWidths(width)
	leftWidth, rightWidth = leftWidth-splitCodePrefix, rightWidth-splitCodePrefix
	if inline {
		leftWidth, rightWidth = width-inlineCodePrefix, width-inlineCodePrefix
	}
	appendPair := func(pair diffPair, section string) {
		left := wrapDiffLine(pair.left, leftWidth, wrap)
		right := wrapDiffLine(pair.right, rightWidth, wrap)
		if inline && pair.right.number != 0 {
			left = nil
		}
		for i := 0; i < max(len(left), len(right)); i++ {
			part := diffPair{kind: pair.kind}
			if i < len(left) {
				part.left = left[i]
			}
			if i < len(right) {
				part.right = right[i]
			}
			rows = append(rows, shownRow{pair: part, raw: pair, section: section, origin: origin, continued: i > 0})
		}
	}
	for _, hunk := range view.hunks {
		rows = append(rows, shownRow{label: hunk.title, hunk: true, origin: origin})
		origin++
		for _, pair := range hunk.rows {
			switch {
			case inline && pair.kind == '~':
				appendPair(diffPair{left: pair.left, kind: '-'}, hunk.section)
				appendPair(diffPair{right: pair.right, kind: '+'}, hunk.section)
			default:
				appendPair(pair, hunk.section)
			}
			origin++
		}
	}
	for _, note := range view.notes {
		for _, line := range strings.Split(note, "\n") {
			rows = append(rows, shownRow{label: line, origin: origin})
			origin++
		}
	}
	if len(rows) == 0 {
		rows = append(rows, shownRow{label: "两个版本的文本内容相同。"})
	}
	return rows
}

func wrapDiffLine(line diffLine, width int, wrap bool) []diffLine {
	if line.number == 0 {
		return nil
	}
	if !wrap {
		return []diffLine{line}
	}
	text := plain(strings.ReplaceAll(line.text, "\t", "    "))
	parts := strings.Split(ansi.Hardwrap(text, max(2, width), true), "\n")
	lines := make([]diffLine, 0, len(parts))
	for _, part := range parts {
		lines = append(lines, diffLine{number: line.number, text: part})
	}
	return lines
}

func (v *viewer) reflowDiff() {
	if v.diffBusy || v.shownFile == "" && len(v.shownDiff.hunks)+len(v.shownDiff.notes) == 0 {
		return
	}
	width := v.width
	for _, area := range v.layout() {
		if area.pane == diffPane {
			width = area.width
			if area.x+area.width < v.width {
				width--
			}
			break
		}
	}
	old := v.diffRows
	v.diffRows = buildDiffRows(v.shownDiff, width, v.diffInline, v.diffWrap)
	v.diffScroll = reflowIndex(old, v.diffRows, v.diffScroll, "")
	if v.diffAnchor >= 0 {
		v.diffAnchor = reflowIndex(old, v.diffRows, v.diffAnchor, v.diffSide)
	}
	v.jumpDiff(reflowIndex(old, v.diffRows, v.diffCursor, v.diffSide))
}

func reflowIndex(previous, current []shownRow, index int, side string) int {
	if index < 0 || index >= len(previous) {
		return 0
	}
	origin := previous[index].origin
	matchSide := side != "" && lineOnSide(previous[index].raw, side).number != 0
	matches := func(row shownRow) bool {
		return row.origin == origin && (!matchSide || lineOnSide(row.raw, side).number != 0)
	}
	part := 0
	for i := index - 1; i >= 0 && matches(previous[i]); i-- {
		part++
	}
	start := slices.IndexFunc(current, matches)
	if start < 0 {
		return max(0, slices.IndexFunc(current, func(row shownRow) bool { return row.origin == origin }))
	}
	for part > 0 && start+1 < len(current) && matches(current[start+1]) {
		start++
		part--
	}
	return start
}

func (v *viewer) moveDiff(delta int) {
	v.selectDiffRow(v.diffCursor+delta, false, "")
}

func (v *viewer) selectDiffRow(row int, extend bool, side string) {
	if len(v.diffRows) == 0 {
		return
	}
	if !extend {
		v.diffAnchor, v.diffSide = -1, side
	} else if v.diffAnchor < 0 {
		v.diffAnchor = v.diffCursor
		if v.diffSide == "" {
			v.diffSide = side
		}
		v.diffSide = reviewSide(v.diffRows[v.diffAnchor].raw, v.diffSide)
		if v.diffSide == "" {
			v.diffSide = reviewSide(v.diffRows[position(row, len(v.diffRows))].raw, side)
		}
	}
	v.jumpDiff(row)
}

func (v *viewer) jumpDiff(row int) {
	v.diffCursor = position(row, len(v.diffRows))
	capacity := v.rowCapacity(diffPane)
	if capacity == 0 {
		return
	}
	start := min(v.diffScroll, v.diffCursor)
	start = max(start, v.diffCursor-capacity+1)
	v.diffScroll = min(start, max(0, len(v.diffRows)-capacity))
}

func (v *viewer) jumpHunk(step int) {
	for i := v.diffCursor + step; i >= 0 && i < len(v.diffRows); i += step {
		if v.diffRows[i].hunk {
			v.diffScroll = i
			v.selectDiffRow(i, false, "")
			return
		}
	}
}

const diffNavButtonWidth = 10
const diffOptionButtonWidth = 9

func (v *viewer) diffNavigation() string {
	status := " Shift+↑↓ 选行 · m 评论 · M 管理"
	if v.diffAnchor >= 0 {
		status = " m 评论选区 · Esc 取消"
	} else if len(v.diffRows) != 0 {
		status = fmt.Sprintf(" %d/%d 行 ·", v.diffCursor+1, len(v.diffRows)) + status
	}
	mode, wrap := " T 内联", " w 换行"
	if v.diffInline {
		mode = " T 并排"
	}
	if v.diffWrap {
		wrap = " w 不换行"
	}
	return fit(" p 上一处", diffNavButtonWidth) + fit(" n 下一处", diffNavButtonWidth) +
		fit(mode, diffOptionButtonWidth) + fit(wrap, diffOptionButtonWidth) + status
}

func (v *viewer) drawDiff(put func(int, string), width, capacity int) {
	heading := " 选择文件以查看差异"
	var bookmarks []reviewComment
	if file, ok := v.currentDiffFile(); ok {
		bookmarks = v.diffBookmarks(file)
		heading = " " + plain(file.path) + " · " + plain(v.shownDiff.title)
		if v.diffBusy {
			heading = " " + plain(file.path) + " · 正在读取差异…"
		}
	}
	put(1, fit(heading, max(1, width-lipgloss.Width(editorButton)))+mutedStyle.Render(editorButton))
	leftWidth, rightWidth := splitDiffWidths(width)
	divider := mutedStyle.Render("│")
	if v.diffInline {
		put(2, mutedStyle.Render(" 内联  "+plain(v.shownDiff.before)+" → "+plain(v.shownDiff.after)))
	} else {
		put(2, mutedStyle.Render(fit(" "+plain(v.shownDiff.before), leftWidth))+divider+
			mutedStyle.Render(fit(" "+plain(v.shownDiff.after), rightWidth)))
	}
	start := v.diffScroll
	for i := start; i < min(len(v.diffRows), start+capacity); i++ {
		row := v.diffRows[i]
		selected := v.diffAnchor >= 0 && i >= min(v.diffAnchor, v.diffCursor) && i <= max(v.diffAnchor, v.diffCursor)
		beforeFlag := bookmarked(bookmarks, reviewBefore, row.section, row.raw.left)
		afterFlag := bookmarked(bookmarks, reviewAfter, row.section, row.raw.right)
		var text string
		if row.label != "" {
			text = mutedStyle.Render(" " + plain(row.label))
		} else if v.diffInline {
			line, mark, style := row.pair.right, "", lipgloss.NewStyle()
			switch row.pair.kind {
			case '+':
				mark, style = "+", insertStyle
			case '-':
				line, mark, style = row.pair.left, "-", deleteStyle
			}
			text = v.diffCell(line, width, row.continued, beforeFlag || afterFlag, fit(mark, 2), style)
			if selected && lineOnSide(row.raw, v.diffSide).number != 0 {
				text = selectStyle.Render(text)
			}
		} else {
			leftStyle, rightStyle := lipgloss.NewStyle(), lipgloss.NewStyle()
			if row.pair.kind == '-' || row.pair.kind == '~' {
				leftStyle = deleteStyle
			}
			if row.pair.kind == '+' || row.pair.kind == '~' {
				rightStyle = insertStyle
			}
			left := v.diffCell(row.pair.left, leftWidth, row.continued, beforeFlag, "", leftStyle)
			right := v.diffCell(row.pair.right, rightWidth, row.continued, afterFlag, "", rightStyle)
			if selected && v.diffSide == reviewBefore && row.pair.left.number != 0 {
				left = selectStyle.Render(left)
			} else if selected && v.diffSide == reviewAfter && row.pair.right.number != 0 {
				right = selectStyle.Render(right)
			}
			text = left + divider + right
		}
		if i == v.diffCursor && v.focus == diffPane {
			text = cursorStyle.Render(fit(text, width))
		}
		put(3+i-start, text)
	}
}

func (v *viewer) diffCell(line diffLine, width int, continued, bookmarked bool, mark string, style lipgloss.Style) string {
	codeWidth := width - splitCodePrefix - lipgloss.Width(mark)
	if line.number == 0 || codeWidth <= 0 {
		return fit("", width)
	}
	text := plain(strings.ReplaceAll(line.text, "\t", "    "))
	if !v.diffWrap {
		text = ansi.Cut(text, v.diffColumn, v.diffColumn+codeWidth)
	}
	prefix, flag := fmt.Sprintf("%5d ", line.number), " "
	if continued {
		prefix, mark = strings.Repeat(" ", splitCodePrefix-1), fit("", lipgloss.Width(mark))
	} else if bookmarked {
		flag = reviewStyle.Render(reviewFlag)
	}
	return flag + mutedStyle.Render(prefix) + style.Render(mark+fit(text, codeWidth))
}

func (v *viewer) modalWidth() int    { return min(72, v.width-4) }
func (v *viewer) modalPageSize() int { return max(1, v.height-6) }

func (v *viewer) modalLines() []string {
	var lines []string
	for _, line := range strings.Split(v.modalText, "\n") {
		lines = append(lines, strings.Split(ansi.Hardwrap(plain(line), max(1, v.modalWidth()-4), true), "\n")...)
	}
	return lines
}

func (v *viewer) moveModal(delta int) {
	v.modalScroll = max(0, min(v.modalScroll+delta, len(v.modalLines())-v.modalPageSize()))
}

func (v *viewer) modalView(background []string) []string {
	width := v.modalWidth()
	footer := " q / Esc 关闭 · ↑↓ 翻看"
	var lines []string
	switch v.modal {
	case "添加 SVN 来源":
		lines = strings.Split(v.locationInput.View(), "\n")
		footer = " Ctrl+S 添加 · Esc 取消"
	case reviewEditModal:
		lines = append([]string{plain(reviewLine(v.reviewDraft))}, strings.Split(v.reviewInput.View(), "\n")...)
		if v.reviewNotice != "" {
			lines = append(lines, plain(v.reviewNotice))
		}
		footer = " Ctrl+S 保存 · Esc 返回"
	case reviewListModal:
		lines = v.reviewListLines()
		footer = " e 编辑 · d 删除 · y 复制 · Enter 跳转 · Esc 关闭"
	default:
		all := v.modalLines()
		start := min(v.modalScroll, max(0, len(all)-v.modalPageSize()))
		lines = all[start:min(len(all), start+v.modalPageSize())]
	}
	bodyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#F0FAF3")).Background(lipgloss.Color("#253A31"))
	frame := []string{
		titleStyle.Render("╭" + strings.Repeat("─", width-2) + "╮"),
		titleStyle.Render("│ " + fit(v.modal, width-4) + " │"),
	}
	for _, line := range lines {
		frame = append(frame, bodyStyle.Render("│ "+fit(line, width-4)+" │"))
	}
	frame = append(frame, titleStyle.Render("│ "+fit(footer, width-4)+" │"),
		titleStyle.Render("╰"+strings.Repeat("─", width-2)+"╯"))
	rows := slices.Clone(background)
	x, y := (v.width-width)/2, (v.height-len(frame))/2
	for i, line := range frame {
		base := background[y+i]
		left := fit(ansi.Cut(base, 0, x), x)
		right := fit(ansi.Cut(base, x+width, v.width), v.width-x-width)
		rows[y+i] = left + line + right
	}
	return rows
}

func (v *viewer) reviewListLines() []string {
	mode := "待归档"
	if v.reviewArchived {
		mode = "已归档"
	}
	items := v.reviewItems()
	rows := []string{
		fmt.Sprintf("%s · %d 条 · Tab 切换", mode, len(items)),
		"a 归档全部待处理评论并复制",
	}
	if v.modalText != "" {
		rows = append(rows, plain(v.modalText))
	}
	if v.reviewNotice != "" {
		rows = append(rows, plain(v.reviewNotice))
	}
	capacity := max(1, v.modalPageSize()-len(rows))
	cursor := position(v.reviewCursor, len(items))
	start := scrollStart(cursor, len(items), capacity)
	for i := start; i < min(len(items), start+capacity); i++ {
		marker := "  "
		if i == cursor {
			marker = "› "
		}
		item := items[i]
		preview := plain(strings.Join(strings.Fields(item.Text), " "))
		rows = append(rows, marker+plain(reviewLine(item))+" · "+preview)
	}
	return rows
}

func (v *viewer) mouse(msg tea.MouseMsg) tea.Cmd {
	if msg.Action == tea.MouseActionRelease || msg.Action == tea.MouseActionPress {
		v.diffDragging = false
	}
	if v.modal != "" {
		if msg.Button == tea.MouseButtonWheelUp {
			v.moveModal(-2)
		}
		if msg.Button == tea.MouseButtonWheelDown {
			v.moveModal(2)
		}
		return nil
	}
	if msg.Y == 0 && msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
		switch {
		case msg.X >= 16 && msg.X < 28:
			return v.setLocal(false)
		case msg.X >= 28 && msg.X < 43:
			return v.setLocal(true)
		case msg.X >= 43 && msg.X < 52:
			v.help()
		case msg.X >= 52 && msg.X < 64:
			v.showIssues()
		}
		return nil
	}
	if msg.Y == 1 && msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
		if index := msg.X / panelTabWidth; index >= 0 && index < len(panelOrder) {
			pane := panelOrder[index]
			cmd := v.focusPanel(pane)
			v.setPanelFolded(pane, false)
			return cmd
		}
		return nil
	}
	for _, area := range v.layout() {
		if msg.X < area.x || msg.X >= area.x+area.width || msg.Y < area.y || msg.Y >= area.y+area.height {
			continue
		}
		if msg.Button == tea.MouseButtonWheelUp || msg.Button == tea.MouseButtonWheelDown {
			step := 3
			if msg.Button == tea.MouseButtonWheelUp {
				step = -3
			}
			if area.pane == diffPane {
				v.endFilter()
				v.setPaneFocus(diffPane)
				v.moveDiff(step)
			} else {
				cursor, count := v.paneCursor(area.pane)
				*cursor = position(*cursor+step, count)
			}
			return nil
		}
		if msg.Action == tea.MouseActionPress && msg.Button == tea.MouseButtonLeft {
			return v.clickPanel(area, msg)
		}
		if area.pane == diffPane && v.diffDragging && msg.Action == tea.MouseActionMotion && msg.Button == tea.MouseButtonLeft {
			row := msg.Y - area.y
			if row >= 3 && row < area.height-1 {
				v.selectDiffRow(v.diffScroll+row-3, true, "")
			}
			return nil
		}
	}
	return nil
}

func (v *viewer) clickPanel(area panelArea, msg tea.MouseMsg) tea.Cmd {
	pane, row, column := area.pane, msg.Y-area.y, msg.X-area.x
	if row == 0 {
		v.fold(pane)
		return nil
	}
	v.endFilter()
	v.setPaneFocus(pane)
	switch {
	case pane == historyPane && row == 1:
		return v.focusFilter(historyPane)
	case pane == filesPane && row == 2:
		return v.focusFilter(filesPane)
	case pane == sourcePane && row == 1:
		switch {
		case column < 7:
			return v.addDialog()
		case column < 14:
			return v.toggleAll()
		default:
			return v.removeSource()
		}
	case pane == filesPane && row == 1:
		if column < 12 {
			return v.toggleFileView()
		} else if v.localMode {
			v.unversioned = !v.unversioned
		}
		return v.rebuildFiles()
	case pane == historyPane && row == area.height-1:
		return v.requireMore()
	case pane == diffPane:
		switch {
		case row == 1 && column >= area.width-lipgloss.Width(editorButton)-1:
			return v.openEditor()
		case area.height >= 4 && row == area.height-1 && column < 2*diffNavButtonWidth:
			if column < diffNavButtonWidth {
				v.jumpHunk(-1)
			} else {
				v.jumpHunk(1)
			}
		case area.height >= 4 && row == area.height-1 && column < 2*diffNavButtonWidth+diffOptionButtonWidth:
			v.toggleDiffMode()
		case area.height >= 4 && row == area.height-1 && column < 2*(diffNavButtonWidth+diffOptionButtonWidth):
			v.toggleDiffWrap()
		case row >= 3 && row < area.height-1:
			index := v.diffScroll + row - 3
			if index < len(v.diffRows) {
				side := ""
				if !v.diffInline {
					leftWidth, _ := splitDiffWidths(area.width)
					side = reviewAfter
					if column < leftWidth {
						side = reviewBefore
					}
				}
				v.selectDiffRow(index, msg.Shift, side)
				v.diffDragging = true
			}
		}
		return nil
	}
	cursor, count := v.paneCursor(pane)
	top, bottom := panelEdges(pane)
	capacity := max(0, area.height-top-bottom)
	index := scrollStart(*cursor, count, capacity) + row - top
	if row < top || row >= area.height-bottom || index >= count {
		return nil
	}
	*cursor = index
	switch pane {
	case sourcePane:
		return v.toggleSource(index)
	case historyPane:
		mode := "one"
		if msg.Shift {
			mode = "range"
		} else if msg.Ctrl {
			mode = "toggle"
		}
		return v.selectCommit(index, mode)
	default:
		return v.activateFile(index)
	}
}
