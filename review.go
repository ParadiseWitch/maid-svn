package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"
)

const (
	reviewListModal = "Review 评论"
	reviewEditModal = "编辑 Review 评论"
	reviewBefore    = "修改前"
	reviewAfter     = "修改后"
)

type reviewTarget struct {
	Key, Source, SourceName, Root, Scope, UUID, LocalRoot string
	Path, Status, Kind, Base                              string
	Local                                                 bool
	Ranges                                                [][3]int
}

type reviewComment struct {
	ID, Text, Side, Context, Compare string
	Target                           reviewTarget
	Line                             int
	EndLine                          int    `json:",omitempty"`
	Section                          string `json:",omitempty"`
	Created, Updated, Archived       time.Time
}

func targetForReview(file fileEntry, local bool) reviewTarget {
	item := reviewTarget{Key: file.key, Source: file.source.id, SourceName: file.source.name,
		Root: file.source.root, Scope: file.source.scope, UUID: file.source.uuid, LocalRoot: file.source.local,
		Path: file.path, Status: file.status, Kind: file.kind, Base: file.base, Local: local}
	for _, versions := range file.ranges {
		item.Ranges = append(item.Ranges, [3]int{versions.base, versions.first, versions.end})
	}
	return item
}

func (target reviewTarget) file() fileEntry {
	item := fileChange{source: source{id: target.Source, name: target.SourceName,
		root: target.Root, scope: target.Scope, uuid: target.UUID, local: target.LocalRoot},
		changedPath: changedPath{path: target.Path, status: target.Status, kind: target.Kind, base: target.Base}}
	for _, versions := range target.Ranges {
		item.ranges = append(item.ranges, revisionRange{versions[0], versions[1], versions[2]})
	}
	return fileEntry{target.Key, item}
}

func readReviews(path string) (map[string][]reviewComment, error) {
	projects := map[string][]reviewComment{}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return projects, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &projects); err != nil {
		return nil, err
	}
	if projects == nil {
		return map[string][]reviewComment{}, nil
	}
	return projects, nil
}

func writeReviews(path string, projects map[string][]reviewComment) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(projects, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".reviews-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(data)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(file.Name(), path)
}

func (v *viewer) reviewPath() string {
	return filepath.Join(filepath.Dir(v.settings), "reviews.json")
}

func (v *viewer) changeReviews(change func([]reviewComment) []reviewComment) error {
	path := v.reviewPath()
	projects, err := readReviews(path)
	if err != nil {
		return err
	}
	next := change(projects[v.workspace])
	projects[v.workspace] = next
	if err := writeReviews(path, projects); err != nil {
		return err
	}
	v.reviews = next
	return nil
}

func newReviewID() (string, error) {
	var id [12]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

func reviewLine(comment reviewComment) string {
	rows := fmt.Sprint(comment.Line)
	if comment.EndLine > comment.Line {
		rows = fmt.Sprintf("%d–%d", comment.Line, comment.EndLine)
	}
	line := fmt.Sprintf("%s:%s · %s", comment.Target.Path, rows, comment.Side)
	if comment.Section != "" {
		line += " · " + comment.Section
	}
	return line
}

func lineOnSide(pair diffPair, side string) diffLine {
	if side == reviewBefore {
		return pair.left
	}
	return pair.right
}

func reviewSide(pair diffPair, preferred string) string {
	if preferred == reviewBefore && pair.left.number != 0 {
		return reviewBefore
	}
	if pair.right.number != 0 {
		return reviewAfter
	}
	if pair.left.number != 0 {
		return reviewBefore
	}
	return ""
}

func (v *viewer) reviewSelection() (reviewComment, error) {
	start, end := v.diffCursor, v.diffCursor
	var comment reviewComment
	if v.diffAnchor >= 0 {
		start, end = min(start, v.diffAnchor), max(end, v.diffAnchor)
		comment.Side = v.diffSide
	}
	var lines []string
	last := 0
	for _, row := range v.diffRows[start : end+1] {
		if comment.Side == "" {
			comment.Side = reviewSide(row.raw, v.diffSide)
		}
		line := lineOnSide(row.raw, comment.Side)
		if line.number == 0 {
			continue
		}
		if comment.Line == 0 {
			comment.Line, comment.Section = line.number, row.section
		} else if row.section != comment.Section {
			return reviewComment{}, errors.New("请选择同一版本差异中的代码行。")
		}
		if line.number != last {
			last = line.number
			lines = append(lines, line.text)
		}
	}
	if comment.Line == 0 {
		return reviewComment{}, errors.New("请将差异光标移动到要评论的代码行。")
	}
	if last > comment.Line {
		comment.EndLine = last
	}
	comment.Context = strings.Join(lines, "\n")
	return comment, nil
}

func (v *viewer) diffBookmarks(file fileEntry) []reviewComment {
	target := targetForReview(file, v.diffLocal)
	var items []reviewComment
	for _, item := range v.reviews {
		if item.Target.Key == target.Key && item.Target.Local == target.Local && slices.Equal(item.Target.Ranges, target.Ranges) {
			items = append(items, item)
		}
	}
	return items
}

func bookmarked(items []reviewComment, side, section string, line diffLine) bool {
	for _, item := range items {
		if item.Side != side || line.number < item.Line || line.number > max(item.Line, item.EndLine) {
			continue
		}
		if item.Section == section || item.Section == "" && item.Line == line.number && item.Context == line.text {
			return true
		}
	}
	return false
}

func (v *viewer) makeReview() tea.Cmd {
	file, ok := v.currentDiffFile()
	if !ok || v.diffCursor >= len(v.diffRows) {
		v.openModal(reviewListModal, "请先打开文件差异并选中代码。")
		return nil
	}
	comment, err := v.reviewSelection()
	if err != nil {
		v.openModal(reviewListModal, err.Error())
		return nil
	}
	comment.Target = targetForReview(file, v.diffLocal)
	comment.Compare = strings.TrimSpace(v.shownDiff.title + " · " + v.shownDiff.before + " → " + v.shownDiff.after)
	return v.editReview(comment, false)
}

func (v *viewer) editReview(comment reviewComment, fromList bool) tea.Cmd {
	v.reviewDraft, v.reviewFromList, v.reviewNotice = comment, fromList, ""
	v.openModal(reviewEditModal, "")
	v.reviewInput.SetValue(comment.Text)
	v.reviewInput.CursorEnd()
	return v.reviewInput.Focus()
}

func (v *viewer) endReviewEdit() {
	v.reviewInput.Blur()
	if v.reviewFromList {
		v.modal = reviewListModal
	} else {
		v.modal = ""
	}
}

func (v *viewer) saveReview() {
	text := strings.TrimSpace(v.reviewInput.Value())
	if text == "" {
		v.reviewNotice = "请输入评论内容。"
		return
	}
	comment := v.reviewDraft
	now := time.Now().UTC()
	fresh := comment.ID == ""
	if fresh {
		id, err := newReviewID()
		if err != nil {
			v.reviewNotice = err.Error()
			return
		}
		comment.ID, comment.Created = id, now
	}
	comment.Text, comment.Updated = text, now
	err := v.changeReviews(func(items []reviewComment) []reviewComment {
		if fresh {
			return append(items, comment)
		}
		if index := slices.IndexFunc(items, func(item reviewComment) bool { return item.ID == comment.ID }); index >= 0 {
			items[index].Text, items[index].Updated = text, now
		}
		return items
	})
	if err != nil {
		v.reviewNotice = "保存失败：" + err.Error()
		return
	}
	v.reviewNotice = "评论已保存。"
	if fresh {
		v.diffAnchor = -1
	}
	v.endReviewEdit()
}

func (v *viewer) reviewItems() []reviewComment {
	var result []reviewComment
	for _, item := range v.reviews {
		if item.Archived.IsZero() != v.reviewArchived {
			result = append(result, item)
		}
	}
	slices.Reverse(result)
	return result
}

func (v *viewer) openReviewList() {
	v.openModal(reviewListModal, "")
	v.reviewCursor, v.reviewArchived, v.reviewNotice = 0, false, ""
}

func (v *viewer) reviewKey(key string) tea.Cmd {
	items := v.reviewItems()
	switch key {
	case "esc", "q", "M":
		v.modal = ""
	case "tab":
		v.reviewArchived, v.reviewCursor = !v.reviewArchived, 0
	case "up", "k", "down", "j", "pgup", "pgdown":
		step := 1
		switch key {
		case "up", "k":
			step = -1
		case "pgup":
			step = -v.modalPageSize()
		case "pgdown":
			step = v.modalPageSize()
		}
		v.reviewCursor = position(v.reviewCursor+step, len(items))
	case "a":
		err := v.archiveReviews(clipboard.WriteAll)
		if err != nil {
			v.reviewNotice = err.Error()
		} else {
			v.reviewArchived, v.reviewCursor = true, 0
			v.reviewNotice = "已归档并复制到剪贴板。"
		}
	case "e", "d", "enter", "y":
		if len(items) == 0 {
			break
		}
		item := items[position(v.reviewCursor, len(items))]
		switch key {
		case "e":
			return v.editReview(item, true)
		case "d":
			if err := v.changeReviews(func(items []reviewComment) []reviewComment {
				return slices.DeleteFunc(items, func(comment reviewComment) bool { return comment.ID == item.ID })
			}); err != nil {
				v.reviewNotice = err.Error()
			} else {
				v.reviewCursor = position(v.reviewCursor, len(items)-1)
				v.reviewNotice = "评论已删除。"
			}
		case "enter":
			return v.jumpReview(item)
		case "y":
			if err := clipboard.WriteAll(reviewMarkdown([]reviewComment{item})); err != nil {
				v.reviewNotice = "复制失败：" + err.Error()
			} else {
				v.reviewNotice = "已复制当前评论。"
			}
		}
	}
	return nil
}

func (v *viewer) archiveReviews(copyText func(string) error) error {
	path := v.reviewPath()
	projects, err := readReviews(path)
	if err != nil {
		return err
	}
	items := projects[v.workspace]
	var pending []reviewComment
	now := time.Now().UTC()
	for index, item := range items {
		if item.Archived.IsZero() {
			pending = append(pending, item)
			items[index].Archived = now
		}
	}
	if len(pending) == 0 {
		return fmt.Errorf("没有待归档的评论")
	}
	if err := copyText(reviewMarkdown(pending)); err != nil {
		return fmt.Errorf("复制失败：%w", err)
	}
	if err := writeReviews(path, projects); err != nil {
		return fmt.Errorf("评论已复制，归档保存失败：%w", err)
	}
	v.reviews = items
	return nil
}

func reviewMarkdown(items []reviewComment) string {
	var text strings.Builder
	text.WriteString("# SVN Review\n\n")
	for _, item := range items {
		fmt.Fprintf(&text, "## %s\n\n- 来源：%s\n- 差异：%s\n",
			reviewLine(item), item.Target.SourceName, item.Compare)
		if len(item.Target.Ranges) > 0 {
			var versions []string
			for _, group := range item.Target.Ranges {
				versions = append(versions, fmt.Sprintf("r%d–r%d", group[1], group[2]))
			}
			fmt.Fprintf(&text, "- 所选版本：%s\n", strings.Join(versions, "、"))
		}
		if item.Context != "" {
			for _, line := range strings.Split(item.Context, "\n") {
				fmt.Fprintf(&text, "\n> %s", line)
			}
			text.WriteByte('\n')
		}
		fmt.Fprintf(&text, "\n%s\n\n", item.Text)
	}
	return text.String()
}

func (v *viewer) jumpReview(item reviewComment) tea.Cmd {
	v.modal = ""
	v.setLocal(item.Target.Local)
	v.setPanelFolded(diffPane, false)
	file := item.Target.file()
	cmd := v.beginDiff(file, item.Target.Local, "review:"+item.ID)
	v.reviewFile, v.reviewJump = &file, &item
	if cmd == nil && !v.diffBusy {
		v.restoreReviewLine()
	}
	return cmd
}

func (v *viewer) restoreReviewLine() {
	if v.reviewJump == nil {
		return
	}
	item := *v.reviewJump
	v.reviewJump = nil
	anchorText, _, _ := strings.Cut(item.Context, "\n")
	sameNumber := -1
	for index, row := range v.diffRows {
		if item.Section != "" && row.section != item.Section {
			continue
		}
		line := lineOnSide(row.raw, item.Side)
		if line.number == item.Line && sameNumber < 0 {
			sameNumber = index
		}
		if line.number == item.Line && line.text == anchorText {
			v.selectDiffRow(index, false, item.Side)
			return
		}
	}
	if anchorText != "" {
		for index, row := range v.diffRows {
			if item.Section != "" && row.section != item.Section {
				continue
			}
			line := lineOnSide(row.raw, item.Side)
			if line.number != 0 && line.text == anchorText {
				v.selectDiffRow(index, false, item.Side)
				return
			}
		}
	}
	if sameNumber >= 0 {
		v.selectDiffRow(sameNumber, false, item.Side)
	} else if item.Target.Local {
		v.diffFallbackLine = item.Line
		v.shownDiff.notes = append(v.shownDiff.notes, "当前差异里没有原评论行。可按 e 打开对应文件和行。")
		v.reflowDiff()
	}
}
