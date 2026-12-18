package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

type sourceResult struct {
	location string
	manual   bool
	result[source]
}
type scanMsg struct{ entries []sourceResult }
type addMsg struct{ entries []sourceResult }
type logRequest struct {
	src    source
	cursor int
}
type logsMsg struct {
	version  int
	requests []logRequest
	pages    []result[logPage]
}
type localMsg struct {
	version int
	sources []source
	changes []result[[]changedPath]
}
type diffMsg struct {
	version int
	path    string
	view    diffView
	err     error
}

func (v *viewer) sortedSources(active bool) []source {
	var entries []source
	for id, item := range v.sources {
		if !active || !v.disabled[id] {
			entries = append(entries, item)
		}
	}
	slices.SortFunc(entries, func(a, b source) int {
		if n := strings.Compare(strings.ToLower(a.name), strings.ToLower(b.name)); n != 0 {
			return n
		}
		return strings.Compare(a.id, b.id)
	})
	return entries
}

func (v *viewer) sourceNames(ids []string) string {
	var names []string
	for _, id := range ids {
		if item, ok := v.sources[id]; ok {
			names = append(names, item.name)
		}
	}
	return strings.Join(names, " · ")
}

func (v *viewer) scan() tea.Cmd {
	ctx, svn, workspace := v.ctx, v.svn, v.workspace
	manual := slices.Clone(v.pendingManual)
	return func() tea.Msg {
		copies, err := discoverCopies(workspace)
		locations := append(slices.Clone(copies), manual...)
		results := probeAll(ctx, locations, svn.readSource)
		entries := make([]sourceResult, 0, len(results)+1)
		if err != nil {
			entries = append(entries, sourceResult{location: workspace, result: result[source]{err: err}})
		}
		for index, item := range results {
			entries = append(entries, sourceResult{locations[index], index >= len(copies), item})
		}
		return scanMsg{entries}
	}
}

func (v *viewer) addSources(locations []string) tea.Cmd {
	ctx, svn := v.ctx, v.svn
	return func() tea.Msg {
		results := probeAll(ctx, locations, svn.readSource)
		entries := make([]sourceResult, len(results))
		for index, item := range results {
			entries[index] = sourceResult{locations[index], true, item}
		}
		return addMsg{entries}
	}
}

func (v *viewer) acceptSources(entries []sourceResult, adding bool) {
	group, errors := "来源", map[string]string{}
	if adding {
		group = "添加来源"
	} else {
		v.pendingManual = nil
	}
	for _, entry := range entries {
		if entry.err != nil {
			errors[entry.location] = entry.err.Error()
			if entry.manual && !adding {
				v.pendingManual = append(v.pendingManual, entry.location)
			}
			continue
		}
		src := entry.value
		if _, exists := v.sources[src.id]; !exists && entry.manual {
			v.manual[src.id] = entry.location
		}
		v.sources[src.id] = src
		if adding {
			delete(v.disabled, src.id)
		}
	}
	v.issues[group] = errors
	v.rebuildSources()
}

func (v *viewer) rebuildSources() {
	cursor := rowKey(v.sourceRows, v.sourceCursor)
	v.sourceRows = v.sourceRows[:0]
	for _, src := range v.sortedSources(false) {
		v.sourceRows = append(v.sourceRows, src.id)
	}
	v.sourceCursor = position(slices.Index(v.sourceRows, cursor), len(v.sourceRows))
}

func (v *viewer) toggleSource(index int) tea.Cmd {
	id := rowKey(v.sourceRows, index)
	if id == "" {
		return nil
	}
	v.disabled[id] = !v.disabled[id]
	v.save()
	return v.reload()
}

func (v *viewer) toggleAll() tea.Cmd {
	disable := len(v.sortedSources(true)) != 0
	for id := range v.sources {
		v.disabled[id] = disable
	}
	v.save()
	return v.reload()
}

func (v *viewer) removeSource() tea.Cmd {
	key := rowKey(v.sourceRows, v.sourceCursor)
	location, ok := v.manual[key]
	if !ok {
		return nil
	}
	delete(v.sources, key)
	delete(v.manual, key)
	delete(v.disabled, key)
	v.pendingManual = slices.DeleteFunc(v.pendingManual, func(value string) bool { return value == location })
	v.rebuildSources()
	v.save()
	return v.reload()
}

func (v *viewer) reload() tea.Cmd {
	if v.cancelData != nil {
		v.cancelData()
	}
	v.dataCtx, v.cancelData = context.WithCancel(v.ctx)
	v.dataVersion++
	v.cursors, v.commits = map[string]int{}, map[string]commit{}
	v.locals, v.chosen = map[string][]changedPath{}, map[string]bool{}
	v.anchor = ""
	delete(v.issues, "提交")
	delete(v.issues, "本地")
	v.logBusy = false
	var local []source
	for _, src := range v.sortedSources(true) {
		v.cursors[src.id] = -1
		if src.local != "" {
			local = append(local, src)
		}
	}
	v.localBusy = len(local) > 0
	v.clearDiff()
	v.rebuildFiles()
	logs := v.requireMore()
	if !v.localBusy {
		return logs
	}
	ctx, version, svn := v.dataCtx, v.dataVersion, v.svn
	return tea.Batch(logs, func() tea.Msg {
		return localMsg{version, local, probeAll(ctx, local, svn.localChanges)}
	})
}

func (v *viewer) requireMore() tea.Cmd {
	if v.logBusy {
		return nil
	}
	var requests []logRequest
	for _, src := range v.sortedSources(true) {
		if cursor := v.cursors[src.id]; cursor != 0 {
			requests = append(requests, logRequest{src, cursor})
		}
	}
	v.logBusy = len(requests) != 0
	v.rebuildCommits()
	if !v.logBusy {
		return nil
	}
	ctx, version, svn := v.dataCtx, v.dataVersion, v.svn
	return func() tea.Msg {
		results := probeAll(ctx, requests, func(ctx context.Context, req logRequest) (logPage, error) {
			return svn.logs(ctx, req.src, req.cursor)
		})
		return logsMsg{version, requests, results}
	}
}

func (v *viewer) acceptLogs(msg logsMsg) {
	errors := v.issues["提交"]
	if errors == nil {
		errors = map[string]string{}
	}
	for i, page := range msg.pages {
		src := msg.requests[i].src
		if page.err != nil {
			errors[src.name] = page.err.Error()
			v.cursors[src.id] = 0
			continue
		}
		v.cursors[src.id] = page.value.next
		for _, incoming := range page.value.commits {
			previous, exists := v.commits[incoming.id]
			if !exists {
				v.commits[incoming.id] = incoming
				continue
			}
			if !slices.Contains(previous.sources, src.id) {
				previous.sources = append(previous.sources, src.id)
			}
			paths := make(map[string]bool, len(previous.paths))
			for _, change := range previous.paths {
				paths[change.path] = true
			}
			for _, change := range incoming.paths {
				if !paths[change.path] {
					previous.paths = append(previous.paths, change)
				}
			}
			v.commits[incoming.id] = previous
		}
	}
	v.issues["提交"], v.logBusy = errors, false
	v.rebuildCommits()
}

func (v *viewer) acceptLocal(msg localMsg) {
	errors := map[string]string{}
	for i, item := range msg.changes {
		src := msg.sources[i]
		if item.err != nil {
			errors[src.name] = item.err.Error()
		} else {
			v.locals[src.id] = item.value
		}
	}
	v.issues["本地"], v.localBusy = errors, false
}

func (v *viewer) clearDiff() {
	if v.cancelDiff != nil {
		v.cancelDiff()
	}
	v.diffVersion++
	v.shownFile, v.shownSignature = "", ""
	v.reviewFile, v.reviewJump = nil, nil
	v.diffFallbackLine = 0
	v.shownDiff, v.diffRows, v.diffBusy = diffView{}, nil, false
	v.diffCursor, v.diffScroll, v.diffColumn = 0, 0, 0
	v.diffAnchor, v.diffSide, v.diffDragging = -1, "", false
	delete(v.issues, "差异")
}

func (v *viewer) openFile(key string) tea.Cmd {
	file, ok := v.files[key]
	if !ok {
		return nil
	}
	return v.beginDiff(file, v.localMode, fmt.Sprintf("%s:%t:%v", key, v.localMode, file.ranges))
}

func (v *viewer) currentDiffFile() (fileEntry, bool) {
	if v.reviewFile != nil {
		return *v.reviewFile, true
	}
	file, ok := v.files[v.shownFile]
	return file, ok
}

func (v *viewer) beginDiff(file fileEntry, local bool, signature string) tea.Cmd {
	if signature == v.shownSignature {
		return nil
	}
	v.clearDiff()
	v.shownFile, v.shownSignature, v.diffBusy, v.diffLocal = file.key, signature, true, local
	ctx, cancel := context.WithCancel(v.ctx)
	v.cancelDiff = cancel
	version, svn := v.diffVersion, v.svn
	return func() tea.Msg {
		var view diffView
		var err error
		if local {
			view, err = svn.localDiff(ctx, file.fileChange)
		} else {
			view, err = svn.historyDiff(ctx, file.fileChange)
		}
		return diffMsg{version, file.path, view, err}
	}
}
