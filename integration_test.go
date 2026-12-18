package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestWebWorkbench(t *testing.T) {
	svn, err := newSVN("")
	if err != nil {
		t.Skip(err)
	}
	root := createFixture(t, context.Background(), svn)
	const address = "127.0.0.1:8765"
	workbench := &webWorkbench{svn: svn, workspace: root, address: address}
	post := func(endpoint string, body any) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "http://"+address+"/api/"+endpoint, bytes.NewReader(data))
		request.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		workbench.serve(out, request)
		if out.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", endpoint, out.Code, out.Body.String())
		}
		return out
	}
	index := httptest.NewRecorder()
	workbench.serve(index, httptest.NewRequest(http.MethodGet, "http://"+address+"/", nil))
	if index.Code != http.StatusOK || !strings.Contains(index.Body.String(), "maid-svn") {
		t.Fatal("embedded web page was not served")
	}
	blocked := httptest.NewRecorder()
	workbench.serve(blocked, httptest.NewRequest(http.MethodGet, "http://other.example/", nil))
	if blocked.Code != http.StatusForbidden {
		t.Fatal("unexpected host was accepted")
	}
	scan := post("workspace", map[string]string{})
	var data struct {
		Sources []webSource `json:"sources"`
	}
	if err := json.Unmarshal(scan.Body.Bytes(), &data); err != nil || len(data.Sources) != 3 {
		t.Fatalf("workspace sources: %s", scan.Body.String())
	}
	cursors, ids := map[string]string{}, []string{}
	var alpha string
	for _, src := range data.Sources {
		cursors[src.ID] = "HEAD"
		ids = append(ids, src.ID)
		if src.Name == "alpha" {
			alpha = src.ID
		}
	}
	if !strings.Contains(post("log", map[string]any{"cursors": cursors}).Body.String(), "select third") {
		t.Fatal("SVN logs were not served")
	}
	if !strings.Contains(post("status", map[string]any{"ids": ids}).Body.String(), "code.txt") {
		t.Fatal("local changes were not served")
	}
	history := post("diff", webRequest{ID: alpha, Mode: "history", Path: "/alpha/code.txt", Ranges: [][3]int{{2, 3, 3}, {4, 5, 5}}})
	text := history.Body.String()
	if !strings.Contains(text, "selected first") || !strings.Contains(text, "selected third") || strings.Contains(text, "skipped second") {
		t.Fatalf("incorrect combined diff: %s", text)
	}
}

func TestPersistentReviewAndArchive(t *testing.T) {
	svn, err := newSVN("")
	if err != nil {
		t.Skip(err)
	}
	ctx := context.Background()
	root := createFixture(t, ctx, svn)
	settings := filepath.Join(filepath.Dir(root), "settings.json")
	item, err := svn.readSource(ctx, filepath.Join(root, "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	file := fileEntry{item.id + ":code.txt", fileChange{source: item, changedPath: changedPath{path: "code.txt", status: "modified", kind: "file", base: "5"}}}
	view := newViewer(ctx, root, settings, svn)
	view.files[file.key] = file
	view.localMode = true
	view.focus = diffPane
	view.Update(view.openFile(file.key)())
	for index, row := range view.diffRows {
		if row.pair.right.number == 2 {
			view.jumpDiff(index)
			break
		}
	}
	view.makeReview()
	if view.modal != reviewEditModal || view.reviewDraft.Line != 2 {
		t.Fatal("no line was attached to the review")
	}
	view.reviewInput.SetValue("核对这个修改")
	view.saveReview()
	restarted := newViewer(ctx, root, settings, svn)
	if len(restarted.reviews) != 1 || restarted.reviews[0].Text != "核对这个修改" {
		t.Fatal("review was not persisted")
	}
	comment := restarted.reviews[0]
	restarted.editReview(comment, true)
	restarted.reviewInput.SetValue("修改后的评论")
	restarted.saveReview()
	if err := restarted.archiveReviews(func(string) error { return fmt.Errorf("unavailable") }); err == nil || !restarted.reviews[0].Archived.IsZero() {
		t.Fatal("failed clipboard write archived the review")
	}
	var copied string
	if err := restarted.archiveReviews(func(text string) error { copied = text; return nil }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(copied, "修改后的评论") || !strings.Contains(copied, "code.txt:2") || restarted.reviews[0].Archived.IsZero() {
		t.Fatalf("incorrect review export: %s", copied)
	}
	restarted.Update(restarted.jumpReview(restarted.reviews[0])())
	if restarted.focus != diffPane || editorLine(restarted.diffRows, restarted.diffCursor) != 2 {
		t.Fatal("review did not reopen the anchored line")
	}
	if !strings.Contains(restarted.View(), reviewFlag) {
		t.Fatal("a saved single-line review must remain bookmarked after archiving")
	}
	restarted.reviewArchived = true
	restarted.reviewKey("d")
	after := newViewer(ctx, root, settings, svn)
	if len(after.reviews) != 0 {
		t.Fatal("review was not deleted from disk")
	}
}

func TestDiffReviewRangeAndGutter(t *testing.T) {
	root := t.TempDir()
	settings := filepath.Join(root, "settings.json")
	file := fileEntry{key: "test:code.txt", fileChange: fileChange{changedPath: changedPath{path: "code.txt"}}}
	long := strings.Repeat("long line ", 10)
	fixture := diffView{hunks: []diffHunk{{title: "@@ -1 +6 @@", rows: []diffPair{
		{left: diffLine{1, "old first"}, right: diffLine{6, long}, kind: '~'},
		{left: diffLine{2, "old second"}, right: diffLine{7, "new second"}, kind: '~'},
		{left: diffLine{3, "same third"}, right: diffLine{8, "same third"}, kind: '='},
	}}}}
	open := func() *viewer {
		view := newViewer(context.Background(), root, settings, svnClient{})
		view.files[file.key], view.shownFile = file, file.key
		view.focus, view.zoomPane = diffPane, diffPane
		view.Update(tea.WindowSizeMsg{Width: 76, Height: 22})
		view.Update(diffMsg{version: view.diffVersion, view: fixture})
		return view
	}
	view := open()
	key := func(r rune) { view.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}) }
	press := func(key tea.KeyType) { view.Update(tea.KeyMsg{Type: key}) }
	press(tea.KeyDown)
	press(tea.KeyShiftDown)
	key('w')
	key('T')
	key('m')
	if view.modal != reviewEditModal || view.reviewDraft.Line != 6 || view.reviewDraft.EndLine != 7 ||
		view.reviewDraft.Context != long+"\nnew second" {
		t.Fatalf("keyboard range lost code after wrapping or switching diff views: %+v", view.reviewDraft)
	}
	view.reviewInput.SetValue("核对两行")
	press(tea.KeyCtrlS)
	if view.modal != "" || view.diffAnchor != -1 {
		t.Fatal("saving did not close the editor and clear the selection")
	}
	view = open()
	if len(view.reviews) != 1 || view.reviews[0].EndLine != 7 {
		t.Fatalf("range did not persist: %+v", view.reviews)
	}
	if got := strings.Count(view.View(), reviewFlag); got != 2 {
		t.Fatalf("inline gutter should mark two code lines, got %d", got)
	}
	if output := reviewMarkdown(view.reviews); !strings.Contains(output, "code.txt:6–7") || !strings.Contains(output, "> new second") {
		t.Fatalf("export lost the range or the code: %s", output)
	}
	view.reviewJump = &view.reviews[0]
	view.restoreReviewLine()
	if view.diffRows[view.diffCursor].raw.right.number != 6 {
		t.Fatal("a range review must jump to its first line")
	}
	key('T')
	split := view.View()
	if got := strings.Count(split, reviewFlag); got != 2 {
		t.Fatalf("split gutter should mark two code lines, got %d", got)
	}
	for _, row := range strings.Split(split, "\n") {
		left, _, _ := strings.Cut(row, "│")
		if strings.Contains(left, reviewFlag) {
			t.Fatal("the right-hand review was marked in the left gutter")
		}
	}
	key('w')
	area := view.layout()[0]
	mouse := func(row int, action tea.MouseAction, shift bool) {
		view.Update(tea.MouseMsg{X: area.x + 1, Y: area.y + 3 + row, Button: tea.MouseButtonLeft, Action: action, Shift: shift})
	}
	mouse(1, tea.MouseActionPress, false)
	mouse(3, tea.MouseActionMotion, false)
	mouse(3, tea.MouseActionRelease, false)
	key('m')
	if view.reviewDraft.Line != 1 || view.reviewDraft.EndLine != 3 || view.reviewDraft.Side != reviewBefore {
		t.Fatalf("left-side mouse range was anchored to the wrong lines: %+v", view.reviewDraft)
	}
	press(tea.KeyEsc)
	press(tea.KeyEsc)
	if view.diffAnchor >= 0 {
		t.Fatal("Esc did not clear the range")
	}
	mouse(3, tea.MouseActionPress, false)
	mouse(2, tea.MouseActionPress, true)
	key('m')
	if view.reviewDraft.Line != 2 || view.reviewDraft.EndLine != 3 || view.reviewDraft.Side != reviewBefore {
		t.Fatalf("reverse Shift-click selection lost its range: %+v", view.reviewDraft)
	}
}

func TestReleaseChecksum(t *testing.T) {
	data := []byte("release executable")
	hash := sha256.Sum256(data)
	digest := hex.EncodeToString(hash[:])
	checksum, err := checksumFor(digest+"  "+releaseAsset()+"\n", releaseAsset())
	if err != nil || checksum != digest {
		t.Fatal("checksum manifest was not parsed")
	}
	if err := downloadVerified(&bytes.Buffer{}, bytes.NewReader(data), checksum); err != nil {
		t.Fatal(err)
	}
	if err := downloadVerified(&bytes.Buffer{}, strings.NewReader("corrupt"), checksum); err == nil {
		t.Fatal("corrupt release was accepted")
	}
}
