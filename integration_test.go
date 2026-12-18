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
	restarted.reviewArchived = true
	restarted.reviewKey("d")
	after := newViewer(ctx, root, settings, svn)
	if len(after.reviews) != 0 {
		t.Fatal("review was not deleted from disk")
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
