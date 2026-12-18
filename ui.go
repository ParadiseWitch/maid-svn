package main

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
)

const (
	sourcePane  = "source"
	historyPane = "history"
	filesPane   = "files"
	diffPane    = "diff"
)

var panelOrder = []string{sourcePane, historyPane, filesPane, diffPane}
var panelNames = map[string]string{sourcePane: "来源", historyPane: "提交", filesPane: "文件", diffPane: "差异"}
var changeMarks = map[string]string{
	"added": "A", "deleted": "D", "missing": "!", "modified": "M", "replaced": "R",
	"conflicted": "!", "unversioned": "?", "properties": "P", "obstructed": "!", "incomplete": "!",
}

type fileRow struct {
	key, folder, name string
	depth             int
	expanded          bool
}

type viewer struct {
	reviewInput                                        textarea.Model
	reviews                                            []reviewComment
	reviewDraft                                        reviewComment
	reviewFile                                         *fileEntry
	reviewJump                                         *reviewComment
	reviewNotice                                       string
	reviewCursor, diffFallbackLine                     int
	reviewFromList, reviewArchived, diffLocal          bool
	zoomPane                                           string
	diffInline, diffWrap                               bool
	ctx, dataCtx                                       context.Context
	cancelData, cancelDiff                             context.CancelFunc
	svn                                                svnClient
	workspace, settings, editor                        string
	profiles                                           map[string]profile
	sources                                            map[string]source
	manual                                             map[string]string
	pendingManual                                      []string
	disabled, folded, folderState                      map[string]bool
	issues                                             map[string]map[string]string
	commits                                            map[string]commit
	cursors                                            map[string]int
	chosen                                             map[string]bool
	locals                                             map[string][]changedPath
	files                                              map[string]fileEntry
	sourceRows, commitRows                             []string
	fileRows                                           []fileRow
	sourceCursor, commitCursor, fileCursor             int
	anchor, shownFile, shownSignature                  string
	shownDiff                                          diffView
	diffRows                                           []shownRow
	diffCursor, diffScroll, diffColumn, diffAnchor     int
	diffSide                                           string
	diffDragging                                       bool
	search, fileSearch                                 textinput.Model
	filterFocus, focus                                 string
	locationInput                                      textarea.Model
	modal, modalText                                   string
	modalScroll                                        int
	width, height                                      int
	dataVersion, diffVersion                           int
	listView, localMode, unversioned                   bool
	scanning, logBusy, localBusy, diffBusy, editorBusy bool
}

func newViewer(ctx context.Context, workspace, settings string, svn svnClient) *viewer {
	profiles, err := loadProfiles(settings)
	saved := profiles[workspace]
	v := &viewer{
		ctx: ctx, svn: svn, workspace: workspace, settings: settings, editor: "nvim",
		profiles: profiles, sources: map[string]source{}, manual: map[string]string{}, pendingManual: saved.Manual,
		disabled: map[string]bool{}, folded: map[string]bool{}, folderState: map[string]bool{},
		issues: map[string]map[string]string{}, commits: map[string]commit{}, cursors: map[string]int{},
		chosen: map[string]bool{}, locals: map[string][]changedPath{}, files: map[string]fileEntry{},
		width: 100, height: 26, focus: historyPane, listView: saved.List, scanning: true,
		diffInline: saved.DiffInline, diffWrap: saved.DiffWrap, diffAnchor: -1,
	}
	for _, id := range saved.Disabled {
		v.disabled[id] = true
	}
	for _, id := range saved.Folded {
		v.folded[id] = true
	}
	if v.folded[historyPane] {
		v.focus = v.visiblePanels()[0]
	}
	if err != nil {
		v.issues["设置"] = map[string]string{settings: err.Error()}
	}
	if reviews, err := readReviews(v.reviewPath()); err == nil {
		v.reviews = reviews[workspace]
	} else {
		v.issues["评论"] = map[string]string{v.reviewPath(): err.Error()}
	}
	v.search = filterInput("版本、作者、说明  /")
	v.fileSearch = filterInput("文件、路径、来源  /")
	v.locationInput = textarea.New()
	v.locationInput.Prompt, v.locationInput.Placeholder = "", "每行一个工作副本目录或仓库 URL"
	v.locationInput.ShowLineNumbers = false
	v.locationInput.CharLimit = 0
	v.locationInput.SetHeight(6)
	v.reviewInput = textarea.New()
	v.reviewInput.Prompt, v.reviewInput.Placeholder = "", "写下给 Agent 的 Review 评论"
	v.reviewInput.ShowLineNumbers, v.reviewInput.CharLimit = false, 0
	v.resizeInputs()
	return v
}

func filterInput(placeholder string) textinput.Model {
	input := textinput.New()
	input.Prompt, input.Placeholder = " 筛选 ", placeholder
	return input
}

func (v *viewer) Init() tea.Cmd {
	return v.scan()
}

func (v *viewer) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		v.width, v.height = msg.Width, msg.Height
		v.resizeInputs()
	case tea.KeyMsg:
		cmd = v.key(msg)
	case tea.MouseMsg:
		cmd = v.mouse(msg)
	case scanMsg:
		v.scanning = false
		v.acceptSources(msg.entries, false)
		cmd = v.reload()
	case addMsg:
		v.acceptSources(msg.entries, true)
		v.save()
		cmd = v.reload()
		if len(v.issues["添加来源"]) > 0 {
			v.showIssues()
		}
	case logsMsg:
		if msg.version == v.dataVersion {
			v.acceptLogs(msg)
			cmd = v.rebuildFiles()
		}
	case localMsg:
		if msg.version == v.dataVersion {
			v.acceptLocal(msg)
			if v.localMode {
				cmd = v.rebuildFiles()
			}
		}
	case diffMsg:
		if msg.version == v.diffVersion {
			v.diffBusy = false
			v.shownDiff = msg.view
			if msg.err != nil {
				v.shownDiff = diffView{title: "差异读取失败", notes: []string{msg.err.Error()}}
				v.issues["差异"] = map[string]string{msg.path: msg.err.Error()}
			}
			v.reflowDiff()
			v.restoreReviewLine()
		}
	case editorReadyMsg:
		cmd = v.runEditor(msg)
	case editorClosedMsg:
		v.editorBusy = false
		if msg.err != nil {
			v.openModal("打开编辑器", msg.err.Error())
		}
	default:
		cmd = v.updateInput(msg)
	}
	return v, cmd
}

func (v *viewer) visiblePanels() []string {
	ids := make([]string, 0, 4)
	for _, pane := range panelOrder {
		if pane != historyPane || !v.localMode {
			ids = append(ids, pane)
		}
	}
	return ids
}

func (v *viewer) updateInput(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	if v.modal == "添加 SVN 来源" {
		v.locationInput, cmd = v.locationInput.Update(msg)
	} else if v.modal == reviewEditModal {
		v.reviewInput, cmd = v.reviewInput.Update(msg)
	} else if v.filterFocus == historyPane {
		before := v.search.Value()
		v.search, cmd = v.search.Update(msg)
		if v.search.Value() != before {
			v.rebuildCommits()
		}
	} else if v.filterFocus == filesPane {
		before := v.fileSearch.Value()
		v.fileSearch, cmd = v.fileSearch.Update(msg)
		if v.fileSearch.Value() != before {
			cmd = tea.Batch(cmd, v.rebuildFiles())
		}
	}
	return cmd
}

func (v *viewer) endFilter() {
	v.filterFocus = ""
	v.search.Blur()
	v.fileSearch.Blur()
}

func (v *viewer) focusFilter(pane string) tea.Cmd {
	v.endFilter()
	if v.localMode {
		pane = filesPane
	}
	v.setPaneFocus(pane)
	v.filterFocus = pane
	if !v.paneOpen(pane) {
		delete(v.folded, pane)
		v.resizeInputs()
		v.save()
	}
	if pane == historyPane {
		return v.search.Focus()
	}
	return v.fileSearch.Focus()
}

func (v *viewer) key(msg tea.KeyMsg) tea.Cmd {
	key := msg.String()
	if key == "ctrl+q" || key == "ctrl+c" {
		return tea.Quit
	}
	if v.modal == reviewListModal {
		return v.reviewKey(key)
	}
	if v.modal == reviewEditModal {
		switch key {
		case "esc":
			v.endReviewEdit()
		case "ctrl+s":
			v.saveReview()
		default:
			return v.updateInput(msg)
		}
		return nil
	}
	if v.modal != "" {
		switch {
		case key == "esc":
			v.modal = ""
			v.locationInput.Blur()
		case v.modal == "添加 SVN 来源" && key == "ctrl+s":
			return v.submitLocations()
		case v.modal == "添加 SVN 来源":
			return v.updateInput(msg)
		case key == "q" || key == "enter":
			v.modal = ""
		case key == "?" && v.modal == "操作帮助":
			v.modal = ""
		case key == "up":
			v.moveModal(-1)
		case key == "down":
			v.moveModal(1)
		case key == "pgup":
			v.moveModal(-v.modalPageSize())
		case key == "pgdown":
			v.moveModal(v.modalPageSize())
		}
		return nil
	}
	switch key {
	case "f1":
		v.help()
	case "f2":
		return v.toggleFileView()
	case "f3":
		return v.setLocal(!v.localMode)
	case "f4":
		v.showIssues()
	case "f5":
		return v.reload()
	case "f6", "f7", "f8", "f9":
		v.fold(panelOrder[int(key[1]-'6')])
	case "ctrl+e", "f10":
		return v.openEditor()
	case "ctrl+n":
		return v.addDialog()
	case "ctrl+l":
		return v.requireMore()
	case "tab", "shift+tab":
		v.endFilter()
		panes := v.visiblePanels()
		index := slices.Index(panes, v.focus)
		step := 1
		if key == "shift+tab" {
			step = -1
		}
		v.setPaneFocus(panes[(index+step+len(panes))%len(panes)])
	default:
		if v.filterFocus != "" {
			switch key {
			case "enter":
				v.endFilter()
			case "esc":
				pane := v.filterFocus
				v.endFilter()
				if pane == historyPane {
					v.search.SetValue("")
					v.rebuildCommits()
				} else {
					v.fileSearch.SetValue("")
					return v.rebuildFiles()
				}
			default:
				return v.updateInput(msg)
			}
			return nil
		}
		if key == "/" {
			if v.focus == filesPane || v.focus == diffPane {
				return v.focusFilter(filesPane)
			}
			return v.focusFilter(historyPane)
		}
		switch key {
		case "q":
			return tea.Quit
		case "r":
			return v.reload()
		case "e":
			return v.openEditor()
		case "m":
			if v.focus == diffPane {
				return v.makeReview()
			}
			return nil
		case "M":
			v.openReviewList()
			return nil
		case "?":
			v.help()
			return nil
		case "T":
			if v.focus == diffPane {
				v.toggleDiffMode()
				return nil
			}
			return v.toggleFileView()
		case "w":
			if v.focus == diffPane {
				v.toggleDiffWrap()
			}
			return nil
		case "c":
			cmd := v.focusPanel(historyPane)
			if !v.paneOpen(historyPane) {
				v.setPanelFolded(historyPane, false)
			}
			return cmd
		case "z":
			v.toggleZoom()
			return nil
		case "1", "2", "3", "4":
			return v.focusPanel(panelOrder[int(key[0]-'1')])
		case "+":
			v.setPanelFolded(v.focus, false)
			return nil
		case "-":
			v.setPanelFolded(v.focus, true)
			return nil
		}
		if !v.paneOpen(v.focus) {
			if key == "enter" {
				v.fold(v.focus)
			}
			return nil
		}
		return v.paneKey(key)
	}
	return nil
}

func (v *viewer) paneKey(key string) tea.Cmd {
	if v.focus == diffPane {
		switch key {
		case "left":
			if !v.diffWrap {
				v.diffColumn = max(0, v.diffColumn-4)
			}
		case "right":
			if !v.diffWrap {
				v.diffColumn += 4
			}
		case "up", "k":
			v.moveDiff(-1)
		case "down", "j":
			v.moveDiff(1)
		case "pgup":
			v.moveDiff(-v.rowCapacity(diffPane))
		case "pgdown":
			v.moveDiff(v.rowCapacity(diffPane))
		case "home":
			v.selectDiffRow(0, false, "")
		case "end":
			v.selectDiffRow(len(v.diffRows)-1, false, "")
		case "shift+up":
			v.selectDiffRow(v.diffCursor-1, true, "")
		case "shift+down":
			v.selectDiffRow(v.diffCursor+1, true, "")
		case "esc":
			v.diffAnchor = -1
		case "n", "]":
			v.jumpHunk(1)
		case "p", "[":
			v.jumpHunk(-1)
		}
		return nil
	}
	cursor, count := v.paneCursor(v.focus)
	switch key {
	case "up", "k":
		*cursor = position(*cursor-1, count)
	case "down", "j":
		*cursor = position(*cursor+1, count)
	case "pgup":
		*cursor = position(*cursor-v.rowCapacity(v.focus), count)
	case "pgdown":
		*cursor = position(*cursor+v.rowCapacity(v.focus), count)
	case "home":
		*cursor = 0
	case "end":
		*cursor = position(count-1, count)
	case "shift+up", "shift+down":
		if v.focus == historyPane && count > 0 {
			if v.anchor == "" {
				v.anchor = v.commitRows[*cursor]
			}
			step := 1
			if key == "shift+up" {
				step = -1
			}
			*cursor = position(*cursor+step, count)
			return v.selectCommit(*cursor, "range")
		}
	case "enter", " ":
		if count == 0 {
			return nil
		}
		switch v.focus {
		case sourcePane:
			return v.toggleSource(*cursor)
		case historyPane:
			mode := "one"
			if key == " " {
				mode = "toggle"
			}
			return v.selectCommit(*cursor, mode)
		case filesPane:
			return v.activateFile(*cursor)
		}
	case "left", "h", "right", "l":
		if v.focus == filesPane && !v.listView && count > 0 {
			v.moveTree(key == "right" || key == "l")
		}
	case "a":
		if v.focus == sourcePane {
			return v.toggleAll()
		}
	case "delete":
		if v.focus == sourcePane {
			return v.removeSource()
		}
	case "u":
		if v.focus == filesPane && v.localMode {
			v.unversioned = !v.unversioned
			return v.rebuildFiles()
		}
	case "t":
		if v.focus == filesPane {
			return v.toggleFileView()
		}
	}
	return nil
}

func (v *viewer) paneCursor(pane string) (*int, int) {
	switch pane {
	case sourcePane:
		return &v.sourceCursor, len(v.sourceRows)
	case historyPane:
		return &v.commitCursor, len(v.commitRows)
	default:
		return &v.fileCursor, len(v.fileRows)
	}
}

func position(index, count int) int { return max(0, min(index, count-1)) }

func rowKey(rows []string, index int) string {
	if index >= 0 && index < len(rows) {
		return rows[index]
	}
	return ""
}

func (v *viewer) fold(pane string) {
	v.setPanelFolded(pane, v.paneOpen(pane))
}

func (v *viewer) paneOpen(pane string) bool {
	return pane == v.zoomPane || !v.folded[pane]
}

func (v *viewer) setPaneFocus(pane string) {
	v.focus = pane
	if v.zoomPane != "" && v.zoomPane != pane {
		v.zoomPane = ""
		v.resizeInputs()
	}
}

func (v *viewer) toggleZoom() {
	if v.zoomPane == v.focus {
		v.zoomPane = ""
	} else {
		v.zoomPane = v.focus
	}
	v.resizeInputs()
}

func (v *viewer) toggleDiffMode() {
	v.diffInline = !v.diffInline
	v.reflowDiff()
	v.save()
}

func (v *viewer) toggleDiffWrap() {
	v.diffWrap = !v.diffWrap
	v.reflowDiff()
	v.save()
}

func (v *viewer) setPanelFolded(pane string, folded bool) {
	if pane == historyPane && v.localMode {
		return
	}
	v.endFilter()
	v.setPaneFocus(pane)
	if folded && v.zoomPane == pane {
		v.zoomPane = ""
		v.resizeInputs()
	}
	if folded == v.folded[pane] {
		return
	}
	if folded {
		v.folded[pane] = true
	} else {
		delete(v.folded, pane)
	}
	v.resizeInputs()
	v.save()
}

func (v *viewer) focusPanel(pane string) tea.Cmd {
	v.endFilter()
	var cmd tea.Cmd
	if pane == historyPane && v.localMode {
		cmd = v.setLocal(false)
	}
	v.setPaneFocus(pane)
	return cmd
}

func (v *viewer) toggleFileView() tea.Cmd {
	v.endFilter()
	v.setPaneFocus(filesPane)
	if !v.paneOpen(filesPane) {
		delete(v.folded, filesPane)
		v.resizeInputs()
	}
	v.listView = !v.listView
	v.save()
	return v.rebuildFiles()
}

func (v *viewer) setLocal(local bool) tea.Cmd {
	if local == v.localMode {
		return nil
	}
	v.endFilter()
	v.localMode = local
	v.zoomPane = ""
	v.focus = historyPane
	if local {
		v.focus = filesPane
	}
	v.clearDiff()
	v.resizeInputs()
	return v.rebuildFiles()
}

func (v *viewer) save() {
	saved := profile{List: v.listView, DiffInline: v.diffInline, DiffWrap: v.diffWrap, Manual: slices.Clone(v.pendingManual)}
	for _, location := range v.manual {
		saved.Manual = append(saved.Manual, location)
	}
	for key, off := range v.disabled {
		if off {
			saved.Disabled = append(saved.Disabled, key)
		}
	}
	for key, closed := range v.folded {
		if closed {
			saved.Folded = append(saved.Folded, key)
		}
	}
	slices.Sort(saved.Manual)
	saved.Manual = slices.Compact(saved.Manual)
	slices.Sort(saved.Disabled)
	slices.Sort(saved.Folded)
	v.profiles[v.workspace] = saved
	if err := saveProfiles(v.settings, v.profiles); err != nil {
		v.issues["设置"] = map[string]string{v.settings: err.Error()}
	}
}

func (v *viewer) openModal(title, text string) {
	v.endFilter()
	v.modal, v.modalText, v.modalScroll = title, text, 0
}

func (v *viewer) help() {
	v.openModal("操作帮助", "q 退出   r 刷新   c 提交记录   e 编辑器\n"+
		"/ 筛选当前面板   Esc 清除筛选   ? 帮助\n"+
		"文件区 T 树形 / 列表   差异区 T 并排 / 内联   w 换行\n"+
		"F3 提交 / 本地   Ctrl+N 添加来源\n"+
		"1 来源   2 提交   3 文件   4 差异   Tab 切换焦点\n"+
		"+ 展开   - 折叠   z 最大化 / 恢复\n"+
		"↑ / ↓  移动    Enter  单选、展开目录或打开文件\n"+
		"文件树   h / j / k / l 对应左 / 下 / 上 / 右\n"+
		"空格 多选提交或切换来源   Shift+↑ / ↓ 连选   Ctrl+L 加载更早提交\n"+
		"差异   ← / → 横向   PgUp / PgDn 翻页   n / p 下一处 / 上一处")
	v.modalText += "\nReview   Shift+↑ / ↓ 连选差异行   Esc 取消选区\n" +
		"鼠标拖选或 Shift+点击   m 写评论   M 管理评论"
}

func (v *viewer) showIssues() {
	var details []string
	for group, entries := range v.issues {
		for name, message := range entries {
			details = append(details, group+" · "+name+"\n"+message)
		}
	}
	slices.Sort(details)
	if len(details) == 0 {
		details = append(details, "当前没有读取错误。")
	}
	v.openModal("SVN 读取详情", strings.Join(details, "\n\n"))
}

func (v *viewer) addDialog() tea.Cmd {
	v.openModal("添加 SVN 来源", "")
	v.locationInput.Reset()
	return v.locationInput.Focus()
}

func (v *viewer) submitLocations() tea.Cmd {
	v.modal = ""
	v.locationInput.Blur()
	var locations []string
	for _, line := range strings.Split(v.locationInput.Value(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if !strings.Contains(line, "://") && !filepath.IsAbs(line) {
			line = filepath.Join(v.workspace, line)
		}
		if !slices.Contains(locations, line) {
			locations = append(locations, line)
		}
	}
	if len(locations) == 0 {
		return nil
	}
	return v.addSources(locations)
}

func filterTerms(query string) []string {
	return strings.Fields(strings.ToLower(strings.ReplaceAll(query, "\\", "/")))
}

func matchesTerms(terms []string, text string) bool {
	text = strings.ToLower(strings.ReplaceAll(text, "\\", "/"))
	for _, term := range terms {
		if !strings.Contains(text, term) {
			return false
		}
	}
	return true
}

func (v *viewer) rebuildCommits() {
	cursor := rowKey(v.commitRows, v.commitCursor)
	terms := filterTerms(v.search.Value())
	var sorted []commit
	for _, row := range v.commits {
		if len(terms) == 0 || matchesTerms(terms, fmt.Sprintf("r%d %s %s %s %s",
			row.revision, row.message, row.author, row.date, v.sourceNames(row.sources))) {
			sorted = append(sorted, row)
		}
	}
	slices.SortFunc(sorted, func(a, b commit) int {
		if a.date != b.date {
			return strings.Compare(b.date, a.date)
		}
		if a.revision != b.revision {
			return b.revision - a.revision
		}
		return strings.Compare(a.id, b.id)
	})
	v.commitRows = v.commitRows[:0]
	for _, row := range sorted {
		v.commitRows = append(v.commitRows, row.id)
	}
	v.commitCursor = position(slices.Index(v.commitRows, cursor), len(v.commitRows))
}

func (v *viewer) selectCommit(index int, mode string) tea.Cmd {
	key := rowKey(v.commitRows, index)
	if key == "" {
		return nil
	}
	switch mode {
	case "toggle":
		if v.chosen[key] {
			delete(v.chosen, key)
		} else {
			v.chosen[key] = true
		}
		v.anchor = key
	case "range":
		start := slices.Index(v.commitRows, v.anchor)
		if start < 0 {
			start = index
			v.anchor = key
		}
		v.chosen = map[string]bool{}
		for _, id := range v.commitRows[min(start, index) : max(start, index)+1] {
			v.chosen[id] = true
		}
	default:
		v.chosen = map[string]bool{key: true}
		v.anchor = key
	}
	v.commitCursor = index
	return v.rebuildFiles()
}

func (v *viewer) rebuildFiles() tea.Cmd {
	if v.localMode {
		v.files = map[string]fileEntry{}
		for id, changes := range v.locals {
			for _, change := range changes {
				if change.status == "unversioned" && !v.unversioned {
					continue
				}
				key := id + ":" + change.path
				v.files[key] = fileEntry{key, fileChange{source: v.sources[id], changedPath: change, display: change.path}}
			}
		}
	} else {
		v.files = selectedChanges(v.commits, v.chosen, v.sortedSources(true))
	}
	v.rebuildFileRows()
	if v.reviewFile != nil {
		return nil
	}
	if v.shownFile != "" {
		if _, ok := v.files[v.shownFile]; ok {
			return v.openFile(v.shownFile)
		}
		v.clearDiff()
	}
	return nil
}

func (v *viewer) rebuildFileRows() {
	terms := filterTerms(v.fileSearch.Value())
	var items []fileEntry
	for _, file := range v.files {
		if matchesTerms(terms, file.path+" "+file.display+" "+file.source.name+" "+file.status) {
			items = append(items, file)
		}
	}
	slices.SortFunc(items, func(a, b fileEntry) int {
		if n := strings.Compare(strings.ToLower(a.source.name), strings.ToLower(b.source.name)); n != 0 {
			return n
		}
		if n := strings.Compare(a.source.id, b.source.id); n != 0 {
			return n
		}
		return strings.Compare(strings.ToLower(a.display), strings.ToLower(b.display))
	})
	marker := ""
	if v.fileCursor >= 0 && v.fileCursor < len(v.fileRows) {
		row := v.fileRows[v.fileCursor]
		marker = row.key + row.folder
	}
	seen := map[string]bool{}
	v.fileRows = v.fileRows[:0]
	for _, file := range items {
		dir, name := filepath.Split(file.display)
		if name == "" || name == "." {
			name = "根目录"
		}
		if v.listView {
			v.fileRows = append(v.fileRows, fileRow{key: file.key, name: name})
			continue
		}
		folders := []string{file.source.name}
		if dir = strings.Trim(dir, "/"); dir != "" {
			folders = append(folders, strings.Split(dir, "/")...)
		}
		path := file.source.id
		visible := true
		for depth, label := range folders {
			if depth != 0 {
				path += "\x00" + label
			}
			expanded, known := v.folderState[path]
			if !known {
				expanded = depth <= 1 || len(items) <= 12
			}
			expanded = expanded || len(terms) != 0
			if !seen[path] {
				v.fileRows = append(v.fileRows, fileRow{folder: path, name: label, depth: depth, expanded: expanded})
				seen[path] = true
			}
			if !expanded {
				visible = false
				break
			}
		}
		if visible {
			v.fileRows = append(v.fileRows, fileRow{key: file.key, name: name, depth: len(folders)})
		}
	}
	index := slices.IndexFunc(v.fileRows, func(row fileRow) bool { return row.key+row.folder == marker })
	if index < 0 && len(terms) > 0 {
		index = slices.IndexFunc(v.fileRows, func(row fileRow) bool { return row.key != "" })
	}
	v.fileCursor = position(index, len(v.fileRows))
}

func (v *viewer) activateFile(index int) tea.Cmd {
	row := v.fileRows[index]
	if row.folder != "" {
		v.folderState[row.folder] = !row.expanded
		v.rebuildFileRows()
		return nil
	}
	return v.openFile(row.key)
}

func (v *viewer) moveTree(expand bool) {
	row := v.fileRows[v.fileCursor]
	if row.folder != "" && row.expanded != expand {
		v.folderState[row.folder] = expand
		v.rebuildFileRows()
	} else if !expand {
		for i := v.fileCursor - 1; i >= 0; i-- {
			if v.fileRows[i].folder != "" && v.fileRows[i].depth < row.depth {
				v.fileCursor = i
				break
			}
		}
	} else if row.expanded && v.fileCursor+1 < len(v.fileRows) {
		v.fileCursor++
	}
}
