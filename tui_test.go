package main

import (
	"context"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

func TestApplySelectedPreservesOnlySelectedChanges(t *testing.T) {
	original := []string{"first\n", "second\n", "third\n"}
	selected := []string{"selected first\n", "second\n", "third\n"}
	before := []string{"selected first\n", "skipped second\n", "third\n"}
	after := []string{"selected first\n", "skipped second\n", "selected third\n"}
	got, ok := applySelected(selected, before, after)
	want := []string{"selected first\n", "second\n", "selected third\n"}
	if !ok || !slices.Equal(got, want) {
		t.Fatalf("selected changes = %q, %t; want %q", got, ok, want)
	}
	if _, ok := applySelected(original, before, after[:1]); ok {
		t.Fatal("overlapping edits should retain the original selected differences")
	}
}

func TestFileTreeVimKeys(t *testing.T) {
	view := &viewer{
		focus: filesPane,
		files: map[string]fileEntry{"code": {
			key: "code", fileChange: fileChange{source: source{id: "copy", name: "module"}, display: "src/code.go"},
		}},
		folderState: map[string]bool{},
	}
	view.rebuildFileRows()
	for _, step := range []struct {
		key      rune
		name     string
		expanded bool
	}{
		{'h', "module", false},
		{'l', "module", true},
		{'l', "src", true},
		{'l', "code.go", false},
		{'h', "src", true},
		{'h', "src", false},
		{'h', "module", true},
		{'j', "src", false},
		{'k', "module", true},
	} {
		view.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{step.key}})
		row := view.fileRows[view.fileCursor]
		if row.name != step.name || row.expanded != step.expanded {
			t.Fatalf("after %q, got %q (expanded=%t), want %q (expanded=%t)",
				step.key, row.name, row.expanded, step.name, step.expanded)
		}
	}
}

func TestPanelShortcutsAndCollapsedLayout(t *testing.T) {
	for _, width := range []int{80, 154} {
		root := t.TempDir()
		view := newViewer(context.Background(), root, filepath.Join(root, "prefs.json"), svnClient{})
		view.Update(tea.WindowSizeMsg{Width: width, Height: 28})
		press := func(key rune) { view.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{key}}) }
		for _, key := range "123" {
			press(key)
			if view.focus != panelOrder[key-'1'] {
				t.Fatalf("%c did not focus its panel", key)
			}
			press('-')
		}
		areas := view.layout()
		if len(areas) != 1 || areas[0] != (panelArea{diffPane, 0, 2, width, 24}) {
			t.Fatalf("at %d columns collapsed panels still occupy the content area: %+v", width, areas)
		}
		press('3')
		press('+')
		if len(view.layout()) != 2 || view.folded[filesPane] {
			t.Fatal("plus did not restore the focused pane")
		}
		press('T')
		if !view.listView || !strings.Contains(view.View(), "T 切树形") {
			t.Fatal("file list is missing the tree switch")
		}
		press('T')
		if view.listView || !strings.Contains(view.View(), "T 切列表") {
			t.Fatal("file tree is missing the list switch")
		}
		view.Update(tea.KeyMsg{Type: tea.KeyF3})
		press('2')
		if view.localMode || view.focus != historyPane {
			t.Fatal("2 did not focus the history view from local changes")
		}
		view.Update(tea.MouseMsg{X: 1, Y: 1, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		if view.focus != sourcePane || view.folded[sourcePane] {
			t.Fatal("clicking the compact source tab did not reopen it")
		}
		press('/')
		for _, key := range "r1+2-3" {
			press(key)
		}
		if view.search.Value() != "r1+2-3" || view.focus != historyPane || view.folded[historyPane] {
			t.Fatal("panel shortcuts intercepted text entered into the filter")
		}
	}
}

func TestPrimaryShortcutsAndFloatingHelp(t *testing.T) {
	root := t.TempDir()
	view := newViewer(context.Background(), root, filepath.Join(root, "prefs.json"), svnClient{})
	view.Update(tea.WindowSizeMsg{Width: 100, Height: 28})
	key := func(ch rune) tea.Cmd {
		_, cmd := view.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{ch}})
		return cmd
	}
	view.setLocal(true)
	view.folded[historyPane] = true
	key('c')
	if view.localMode || view.focus != historyPane || view.folded[historyPane] {
		t.Fatal("c did not open commit history")
	}
	key('/')
	if view.filterFocus != historyPane {
		t.Fatal("/ did not focus the commit filter")
	}
	for _, ch := range "rqe?Tczw" {
		key(ch)
	}
	if view.search.Value() != "rqe?Tczw" || view.modal != "" {
		t.Fatal("shortcuts intercepted text typed into the filter")
	}
	view.Update(tea.KeyMsg{Type: tea.KeyEsc})
	key('3')
	key('/')
	if view.filterFocus != filesPane {
		t.Fatal("/ did not focus the file filter")
	}
	view.Update(tea.KeyMsg{Type: tea.KeyEsc})
	before := view.View()
	key('?')
	help := view.View()
	if view.modal != "操作帮助" || !strings.Contains(help, "╭") || !strings.Contains(help, "SVN Workbench") || !strings.Contains(help, "z 最大化") {
		t.Fatal("help was not shown as a floating window over the workspace")
	}
	for _, row := range strings.Split(help, "\n") {
		if lipgloss.Width(row) > view.width {
			t.Fatalf("help overflows the terminal: %q", row)
		}
	}
	if key('q') != nil || view.modal != "" || view.View() != before {
		t.Fatal("q did not close the help and restore the workspace")
	}
	key('e')
	if view.modal != "打开编辑器" {
		t.Fatal("e did not invoke the editor action")
	}
	view.Update(tea.KeyMsg{Type: tea.KeyEsc})
	version := view.dataVersion
	key('r')
	if view.dataVersion != version+1 {
		t.Fatal("r did not refresh the workspace")
	}
	cmd := key('q')
	if cmd == nil {
		t.Fatal("q did not exit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("q did not issue a Bubble Tea quit")
	}
}

func TestZoomAndDiffDisplayShortcuts(t *testing.T) {
	root := t.TempDir()
	settings := filepath.Join(root, "prefs.json")
	view := newViewer(context.Background(), root, settings, svnClient{})
	view.Update(tea.WindowSizeMsg{Width: 80, Height: 27})
	key := func(ch rune) { view.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{ch}}) }
	key('4')
	key('-')
	original := view.layout()
	key('z')
	if layout := view.layout(); len(layout) != 1 || layout[0].pane != diffPane || layout[0].width != view.width {
		t.Fatalf("z did not maximize the focused pane: %+v", layout)
	}
	key('z')
	if !view.folded[diffPane] || !slices.Equal(view.layout(), original) {
		t.Fatal("z did not restore the prior layout")
	}
	key('+')
	longBefore := strings.Repeat("旧", 50)
	longAfter := strings.Repeat("a ", 45) + "新行尾"
	view.Update(diffMsg{version: view.diffVersion, view: diffView{hunks: []diffHunk{{
		title: "@@ -12 +14 @@",
		rows:  []diffPair{{left: diffLine{12, longBefore}, right: diffLine{14, longAfter}, kind: '~'}},
	}}}})
	view.jumpDiff(1)
	key('w')
	if !view.diffWrap || len(view.diffRows) <= 2 || !view.diffRows[2].continued || editorLine(view.diffRows, view.diffCursor) != 14 {
		t.Fatal("w did not wrap the split diff while retaining its selected change")
	}
	key('T')
	if !view.diffInline || view.listView || view.diffRows[1].pair.kind != '-' {
		t.Fatal("T did not switch the diff to inline mode")
	}
	shownNew := false
	for _, row := range view.diffRows {
		if row.pair.kind == '+' {
			shownNew = true
			break
		}
	}
	if !shownNew {
		t.Fatal("inline diff did not present the addition separately")
	}
	key('w')
	if view.diffWrap || len(view.diffRows) != 3 || view.diffRows[2].pair.right.text != longAfter {
		t.Fatal("w did not turn wrapping off in inline mode")
	}
	key('T')
	if view.diffInline || len(view.diffRows) != 2 {
		t.Fatal("T did not restore the side-by-side diff")
	}
}

func TestDiffNavigation(t *testing.T) {
	root := t.TempDir()
	view := newViewer(context.Background(), root, filepath.Join(root, "prefs.json"), svnClient{})
	view.Update(tea.WindowSizeMsg{Width: 80, Height: 20})
	var fixture diffView
	for _, first := range []int{10, 30, 60} {
		hunk := diffHunk{title: "改动"}
		for line := first; line < first+4; line++ {
			hunk.rows = append(hunk.rows, diffPair{
				left: diffLine{line, "旧内容"}, right: diffLine{line, "新内容"}, kind: '~',
			})
		}
		fixture.hunks = append(fixture.hunks, hunk)
	}
	view.Update(diffMsg{version: view.diffVersion, view: fixture})
	press := func(key tea.KeyType) { view.Update(tea.KeyMsg{Type: key}) }
	runeKey := func(key rune) { view.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{key}}) }
	runeKey('4')
	press(tea.KeyDown)
	if view.focus != diffPane || view.diffCursor != 1 || editorLine(view.diffRows, view.diffCursor) != 10 {
		t.Fatal("4 and down did not select the first changed line")
	}
	runeKey('n')
	if view.diffCursor != 5 || view.diffScroll == 0 {
		t.Fatal("next hunk did not move the cursor and viewport")
	}
	runeKey('n')
	runeKey('p')
	if view.diffCursor != 5 {
		t.Fatal("previous hunk did not return to the second hunk")
	}
	press(tea.KeyEnd)
	end := len(view.diffRows) - 1
	press(tea.KeyPgUp)
	if view.diffCursor != end-view.rowCapacity(diffPane) {
		t.Fatal("page up did not move by a visible page")
	}
	press(tea.KeyRight)
	if view.diffColumn != 4 {
		t.Fatal("right arrow did not scroll horizontally")
	}
	press(tea.KeyLeft)
	press(tea.KeyHome)
	for _, area := range view.layout() {
		if area.pane != diffPane {
			continue
		}
		view.Update(tea.MouseMsg{X: area.x + 1, Y: area.y + 4, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		if view.diffCursor != 1 {
			t.Fatal("mouse did not select the clicked diff line")
		}
		view.Update(tea.MouseMsg{X: area.x + diffNavButtonWidth, Y: area.y + area.height - 1, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		if view.diffCursor != 5 {
			t.Fatal("next-hunk button did not navigate the diff")
		}
	}
	runeKey('-')
	runeKey('+')
	if view.diffCursor != 5 || editorLine(view.diffRows, view.diffCursor) != 30 {
		t.Fatal("opening a collapsed diff did not retain its selected hunk")
	}
}

func TestTerminalFixture(t *testing.T) {
	svn, err := newSVN("")
	if err != nil {
		t.Skip(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	workspace := createFixture(t, ctx, svn)
	settings := filepath.Join(filepath.Dir(workspace), "go-fixture.json")
	view := newViewer(ctx, workspace, settings, svn)
	var run func(tea.Cmd)
	run = func(cmd tea.Cmd) {
		if cmd == nil {
			return
		}
		msg := cmd()
		switch batch := msg.(type) {
		case tea.BatchMsg:
			for _, pending := range batch {
				run(pending)
			}
		default:
			_, next := view.Update(msg)
			run(next)
		}
	}
	press := func(key tea.KeyType) {
		_, command := view.Update(tea.KeyMsg{Type: key})
		run(command)
	}
	typeFilter := func(panel rune, query string) {
		view.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{panel}})
		view.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'/'}})
		view.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(query)})
	}
	run(view.Init())
	if len(view.sources) != 3 || len(view.commits) != 6 || len(view.locals) != 3 {
		t.Fatalf("working copies, commits, status = %d, %d, %d", len(view.sources), len(view.commits), len(view.locals))
	}
	if view.commits[view.commitRows[0]].message != "newer repository commit" {
		t.Fatal("timeline was not ordered by date")
	}
	for _, entry := range view.commits {
		if entry.message == "shared revision" && len(entry.sources) != 2 {
			t.Fatal("same-repository revision was not deduplicated")
		}
	}
	typeFilter('2', "SHARED beta")
	if len(view.commitRows) != 1 || view.commits[view.commitRows[0]].message != "shared revision" {
		t.Fatal("commit filter did not combine message and source terms")
	}
	press(tea.KeyEsc)
	if len(view.commitRows) != 6 || view.filterFocus != "" {
		t.Fatal("commit filter was not cleared")
	}
	for _, revision := range []int{3, 5} {
		for index, id := range view.commitRows {
			if view.commits[id].revision == revision {
				view.commitCursor = index
				break
			}
		}
		press(tea.KeySpace)
	}
	if len(view.chosen) != 2 || len(view.files) != 1 {
		t.Fatal("two selected commits should group a common file")
	}
	press(tea.KeyF2)
	if !view.listView || len(view.fileRows) != 1 {
		t.Fatal("list did not show a single file")
	}
	view.focus = filesPane
	press(tea.KeyEnter)
	diffText := func() string {
		var lines []string
		for _, hunk := range view.shownDiff.hunks {
			for _, row := range hunk.rows {
				if row.right.number > 0 {
					lines = append(lines, row.right.text)
				}
			}
		}
		return strings.Join(lines, "\n")
	}
	combined := diffText()
	if !strings.Contains(combined, "selected first") || !strings.Contains(combined, "selected third") || strings.Contains(combined, "skipped second") {
		t.Fatalf("combined selected changes: %q", combined)
	}
	typeFilter('3', "missing.txt")
	if len(view.fileRows) != 0 || diffText() != combined {
		t.Fatal("file filter should retain the open diff")
	}
	press(tea.KeyEsc)
	if len(view.fileRows) != 1 || view.filterFocus != "" {
		t.Fatal("file filter was not cleared")
	}
	for _, key := range []tea.KeyType{tea.KeyF6, tea.KeyF7, tea.KeyF8, tea.KeyF9} {
		press(key)
	}
	for _, id := range panelOrder {
		if !view.folded[id] {
			t.Fatalf("%s did not collapse", id)
		}
	}
	for _, key := range []tea.KeyType{tea.KeyF6, tea.KeyF7, tea.KeyF8, tea.KeyF9} {
		press(key)
	}
	if diffText() != combined {
		t.Fatal("folding changed the displayed diff")
	}

	for _, width := range []int{80, 154} {
		view.Update(tea.WindowSizeMsg{Width: width, Height: 34})
		rendered := view.View()
		for _, line := range strings.Split(rendered, "\n") {
			if lipgloss.Width(line) > width {
				t.Fatalf("%d-column view wraps: %q", width, line)
			}
		}
	}
	for _, pane := range view.layout() {
		if pane.pane == filesPane {
			view.Update(tea.MouseMsg{X: pane.x + 1, Y: pane.y, Action: tea.MouseActionPress, Button: tea.MouseButtonLeft})
		}
	}
	if !view.folded[filesPane] {
		t.Fatal("mouse could not collapse files panel")
	}
	press(tea.KeyF8)
	press(tea.KeyF3)
	if !view.localMode || len(view.files) != 2 {
		t.Fatal("local working copy changes are incomplete")
	}
	press(tea.KeyF2)
	typeFilter('3', "GAMMA TXT")
	if view.listView || view.visibleFileCount() != 1 || rowKeyForTest(view) == "" {
		t.Fatal("local file filter did not expand the matching tree branch")
	}
	press(tea.KeyEnter)
	press(tea.KeyEnter)
	if !strings.Contains(diffText(), "gamma local") {
		t.Fatal("local diff was not loaded")
	}
	typeFilter('3', "gamma")
	press(tea.KeyEsc)
	_, change := view.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'u'}})
	run(change)
	if len(view.files) != 3 {
		t.Fatal("unversioned changes were not included")
	}

	remote := func(module string) string {
		path := filepath.Join(filepath.Dir(workspace), "main", module)
		return (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")}).String()
	}
	run(view.addSources([]string{remote("alpha"), remote("beta")}))
	if len(view.sources) != 5 || len(view.commits) != 6 {
		t.Fatal("batch add changed deduplicated revision count")
	}

	runtime, stop := context.WithTimeout(ctx, 8*time.Second)
	defer stop()
	fresh := newViewer(runtime, workspace, settings, svn)
	program := tea.NewProgram(trackedViewer{fresh}, tea.WithContext(runtime), tea.WithInput(nil), tea.WithOutput(io.Discard), tea.WithoutRenderer(), tea.WithoutSignalHandler())
	if _, err := program.Run(); err != nil {
		t.Fatal(err)
	}
	if len(fresh.commits) != 6 || len(fresh.locals) != 3 {
		t.Fatal("Bubble Tea program did not process the loaded SVN data")
	}
}

func rowKeyForTest(view *viewer) string {
	for _, row := range view.fileRows {
		if row.key != "" {
			return row.key
		}
	}
	return ""
}

type trackedViewer struct{ *viewer }

func (m trackedViewer) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	_, cmd := m.viewer.Update(msg)
	if len(m.commits) > 0 && len(m.locals) > 0 && !m.logBusy && !m.localBusy {
		return m, tea.Quit
	}
	return m, cmd
}

func TestEditorWorkingFileAndSnapshot(t *testing.T) {
	client, err := newSVN("")
	if err != nil {
		t.Skip(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	workspace := createFixture(t, ctx, client)
	local, err := client.readSource(ctx, filepath.Join(workspace, "alpha"))
	if err != nil {
		t.Fatal(err)
	}
	remote, err := client.readSource(ctx, local.url)
	if err != nil {
		t.Fatal(err)
	}
	file := fileChange{
		source: remote, changedPath: changedPath{path: "/alpha/code.txt", kind: "file"},
		ranges: []revisionRange{{base: 2, first: 3, end: 3}},
	}
	workFile, err := client.prepareEditor(ctx, file, false, []source{local}, 2)
	if err != nil || workFile.temporaryDir != "" || workFile.path != filepath.Join(local.local, "code.txt") {
		t.Fatalf("working copy: %+v, %v", workFile, err)
	}
	snapshot, err := client.prepareEditor(ctx, file, false, nil, 2)
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(snapshot.temporaryDir)
	data, err := os.ReadFile(snapshot.path)
	if err != nil || !strings.Contains(string(data), "original second") || strings.Contains(string(data), "local second") {
		t.Fatalf("versioned snapshot: %q, %v", data, err)
	}
	if expected := []string{"-R", "+2", "--", snapshot.path}; !slices.Equal(editorArgs("nvim.exe", snapshot), expected) {
		t.Fatalf("Neovim args = %q; want %q", editorArgs("nvim.exe", snapshot), expected)
	}
	editor, err := exec.LookPath("nvim")
	if err != nil {
		t.Log("Neovim unavailable; argument and snapshot checks passed")
		return
	}
	args := editorArgs(editor, snapshot)
	args = slices.Insert(args, len(args)-2,
		"-c", "if line('.') != 2 || !&readonly || getline(2) !=# 'original second' | cquit 7 | endif",
		"-c", "qa!")
	invocation := exec.CommandContext(ctx, editor, append([]string{"--headless", "-u", "NONE", "-i", "NONE", "-n"}, args...)...)
	if output, err := invocation.CombinedOutput(); err != nil {
		t.Fatalf("Neovim did not open line 2 of the readonly snapshot: %v\n%s", err, output)
	}
}

func TestListDistinguishesFilesAndDirectories(t *testing.T) {
	client, err := newSVN("")
	if err != nil {
		t.Skip(err)
	}
	ctx := context.Background()
	workspace := createFixture(t, ctx, client)
	local := filepath.Join(workspace, "alpha")
	added := filepath.Join(local, "archive.zip")
	removed := filepath.Join(local, "removed-folder")
	missing := filepath.Join(local, "missing-folder")
	file := filepath.Join(local, "README")
	for _, dir := range []string{added, removed, missing} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(file, []byte("contents"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(command string, args ...string) {
		t.Helper()
		if _, err := client.run(ctx, command, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("add", added, removed, missing, file)
	run("commit", removed, missing, "-m", "add folders for removal")
	run("delete", removed)
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	src, err := client.readSource(ctx, local)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := client.localChanges(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	view := newViewer(ctx, workspace, filepath.Join(filepath.Dir(workspace), "file-kinds.json"), client)
	view.localMode, view.listView = true, true
	view.sources[src.id], view.locals[src.id] = src, changes
	view.rebuildFiles()
	view.Update(tea.WindowSizeMsg{Width: 100, Height: 34})
	rendered := view.View()
	for _, want := range []string{"A ▣ archive.zip/", "D ▣ removed-folder/", "! ▣ missing-folder/", "A · README"} {
		if !strings.Contains(rendered, want) {
			t.Errorf("file list does not display %q", want)
		}
	}
}

func createFixture(t *testing.T, ctx context.Context, client svnClient) string {
	t.Helper()
	admin, err := exec.LookPath("svnadmin")
	if err != nil {
		t.Skip("svnadmin is required to create the local test repositories")
	}
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	run := func(command string, args ...string) {
		t.Helper()
		if _, err := client.run(ctx, command, args...); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, contents string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	repo := func(name string) string {
		t.Helper()
		path := filepath.Join(root, name)
		if output, err := exec.CommandContext(ctx, admin, "create", path).CombinedOutput(); err != nil {
			t.Fatalf("svnadmin create: %v\n%s", err, output)
		}
		return (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(path), "/")}).String()
	}
	main := repo("main")
	run("mkdir", main+"/alpha", main+"/beta", "-m", "create modules")
	alpha, beta := filepath.Join(workspace, "alpha"), filepath.Join(workspace, "beta")
	run("checkout", main+"/alpha", alpha)
	run("checkout", main+"/beta", beta)
	file, other := filepath.Join(alpha, "code.txt"), filepath.Join(beta, "beta.txt")
	write(file, "original first\noriginal second\noriginal third\n")
	write(other, "beta original\n")
	run("add", file, other)
	run("commit", alpha, beta, "-m", "shared revision")
	write(file, "selected first\noriginal second\noriginal third\n")
	run("commit", alpha, "-m", "select first")
	write(file, "selected first\nskipped second\noriginal third\n")
	run("commit", alpha, "-m", "skip second")
	write(file, "selected first\nskipped second\nselected third\n")
	run("commit", alpha, "-m", "select third")
	gamma := filepath.Join(workspace, "gamma")
	run("checkout", repo("side"), gamma)
	gammaFile := filepath.Join(gamma, "gamma.txt")
	write(gammaFile, "gamma original\n")
	run("add", gammaFile)
	run("commit", gamma, "-m", "newer repository commit")
	write(gammaFile, "gamma local\n")
	write(file, "selected first\nlocal second\nselected third\n")
	write(filepath.Join(alpha, "extra.txt"), "unversioned\n")
	return workspace
}
