package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type editorTarget struct {
	path, temporaryDir string
	line               int
}

func editorArgs(executable string, target editorTarget) []string {
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(executable)), ".exe")
	switch name {
	case "nvim", "vim", "vi", "gvim":
		var args []string
		if name == "gvim" {
			args = append(args, "-f")
		}
		if target.temporaryDir != "" {
			args = append(args, "-R")
		}
		if target.line > 0 {
			args = append(args, "+"+strconv.Itoa(target.line))
		}
		return append(args, "--", target.path)
	default:
		return []string{target.path}
	}
}

func editorLine(rows []shownRow, cursor int) int {
	line := func(row shownRow) int {
		if row.pair.right.number != 0 {
			return row.pair.right.number
		}
		return row.pair.left.number
	}
	if cursor < len(rows) && line(rows[cursor]) != 0 {
		return line(rows[cursor])
	}
	for _, row := range rows[cursor:] {
		if row.pair.kind != '=' && line(row) != 0 {
			return line(row)
		}
	}
	for i := cursor - 1; i >= 0; i-- {
		if rows[i].pair.kind != '=' && line(rows[i]) != 0 {
			return line(rows[i])
		}
	}
	return 0
}

func workingFile(file fileChange, local bool, sources []source) string {
	if local {
		path := filepath.Join(file.source.local, filepath.FromSlash(file.path))
		if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
			return path
		}
		return ""
	}
	path, longest := "", -1
	for _, src := range append([]source{file.source}, sources...) {
		if src.local == "" || src.uuid != file.source.uuid || !inScope(file.path, src.scope) || len(src.scope) <= longest {
			continue
		}
		relative := strings.TrimPrefix(file.path, strings.TrimRight(src.scope, "/")+"/")
		candidate := filepath.Join(src.local, filepath.FromSlash(relative))
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			path, longest = candidate, len(src.scope)
		}
	}
	return path
}

func (s svnClient) editorSnapshot(ctx context.Context, file fileChange, local bool) ([]byte, error) {
	if local {
		if file.status == "unversioned" || file.status == "added" {
			return nil, fmt.Errorf("工作副本中的文件已不存在")
		}
		return s.run(ctx, "cat", "--ignore-keywords", "-r", "BASE", "--",
			filepath.Join(file.source.local, filepath.FromSlash(file.path))+"@")
	}
	address, err := file.repositoryURL()
	if err != nil {
		return nil, err
	}
	last := file.ranges[len(file.ranges)-1]
	for _, rev := range slices.Compact([]int{last.end, last.end - 1, last.base}) {
		if rev == 0 {
			continue
		}
		data, err := s.run(ctx, "cat", "--ignore-keywords", "-r", strconv.Itoa(rev), "--", fmt.Sprintf("%s@%d", address, rev))
		if err == nil || !absent(err) {
			return data, err
		}
	}
	return nil, fmt.Errorf("所选版本中找不到这个文件的内容")
}

func (s svnClient) prepareEditor(ctx context.Context, file fileChange, local bool, sources []source, line int) (editorTarget, error) {
	if file.kind == "dir" {
		return editorTarget{}, fmt.Errorf("请选择要打开的文件")
	}
	if path := workingFile(file, local, sources); path != "" {
		return editorTarget{path: path, line: line}, nil
	}
	data, err := s.editorSnapshot(ctx, file, local)
	if err != nil {
		return editorTarget{}, err
	}
	dir, err := os.MkdirTemp("", "svn-workbench-editor-")
	if err != nil {
		return editorTarget{}, err
	}
	path := filepath.Join(dir, filepath.Base(filepath.FromSlash(file.path)))
	if err := os.WriteFile(path, data, 0600); err != nil {
		os.RemoveAll(dir)
		return editorTarget{}, err
	}
	return editorTarget{path: path, line: line, temporaryDir: dir}, nil
}

type editorReadyMsg struct {
	executable string
	target     editorTarget
	err        error
}

type editorClosedMsg struct{ err error }

func (v *viewer) openEditor() tea.Cmd {
	if v.editorBusy {
		return nil
	}
	file, ok := v.currentDiffFile()
	local := v.diffLocal
	if v.focus == filesPane && len(v.fileRows) != 0 {
		file, ok = v.files[v.fileRows[v.fileCursor].key]
		local = v.localMode
	}
	if !ok {
		v.openModal("打开编辑器", "请先在文件面板选中文件，或打开它的差异")
		return nil
	}
	editor, err := exec.LookPath(v.editor)
	if err != nil {
		v.openModal("打开编辑器", fmt.Sprintf("找不到编辑器 %q。启动时可以用 --editor 指定可执行文件", v.editor))
		return nil
	}
	line := 0
	if file.key == v.shownFile {
		line = editorLine(v.diffRows, v.diffCursor)
		if v.diffFallbackLine != 0 {
			line = v.diffFallbackLine
		}
	}
	v.editorBusy = true
	sources, ctx, svn := v.sortedSources(false), v.ctx, v.svn
	return func() tea.Msg {
		target, err := svn.prepareEditor(ctx, file.fileChange, local, sources, line)
		return editorReadyMsg{editor, target, err}
	}
}

func (v *viewer) runEditor(msg editorReadyMsg) tea.Cmd {
	if msg.err != nil {
		v.editorBusy = false
		v.openModal("打开编辑器", msg.err.Error())
		return nil
	}
	cmd := exec.CommandContext(v.ctx, msg.executable, editorArgs(msg.executable, msg.target)...)
	cmd.Dir = filepath.Dir(msg.target.path)
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		if msg.target.temporaryDir != "" {
			os.RemoveAll(msg.target.temporaryDir)
		}
		return editorClosedMsg{err}
	})
}
