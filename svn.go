package main

import (
	"context"
	"encoding/xml"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const logLimit = 40

type svnClient struct {
	executable string
	configDir  string
}

type source struct {
	id, name, location            string
	local, url, root, scope, uuid string
}

type changedPath struct {
	path, status, kind, base string
}

type commit struct {
	id, uuid, date, author, message string
	revision                        int
	sources                         []string
	paths                           []changedPath
}

type logPage struct {
	commits []commit
	next    int
}

type result[T any] struct {
	value T
	err   error
}

func newSVN(config string) (svnClient, error) {
	executable, err := exec.LookPath("svn")
	if err != nil {
		executable = filepath.Join(os.Getenv("ProgramFiles"), "TortoiseSVN", "bin", "svn.exe")
		if _, statErr := os.Stat(executable); statErr != nil {
			return svnClient{}, fmt.Errorf("找不到 svn 命令，请将 SVN 命令行工具加入 PATH")
		}
	}
	if config != "" {
		config, err = filepath.Abs(config)
		if err != nil {
			return svnClient{}, err
		}
		if info, err := os.Stat(config); err != nil || !info.IsDir() {
			return svnClient{}, fmt.Errorf("SVN 配置目录不存在：%s", config)
		}
	} else if appData := os.Getenv("APPDATA"); appData != "" {
		standard := filepath.Join(appData, "Subversion")
		if info, err := os.Stat(standard); err == nil && info.IsDir() {
			config = standard
		}
	}
	return svnClient{executable, config}, nil
}

func (s svnClient) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
	defer cancel()
	flags := []string{name, "--non-interactive", "--no-auth-cache"}
	if s.configDir != "" {
		flags = append(flags, "--config-dir", s.configDir)
	}
	cmd := exec.CommandContext(ctx, s.executable, append(flags, args...)...)
	output, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, fmt.Errorf("SVN %s：%w", name, ctx.Err())
	}
	if failure, ok := err.(*exec.ExitError); ok && len(failure.Stderr) != 0 {
		return nil, fmt.Errorf("%s", strings.TrimSpace(textBytes(failure.Stderr)))
	}
	return output, err
}

func probeAll[T any, R any](ctx context.Context, entries []T, job func(context.Context, T) (R, error)) []result[R] {
	results := make([]result[R], len(entries))
	limit := make(chan struct{}, 6)
	var wait sync.WaitGroup
	for i, entry := range entries {
		wait.Add(1)
		go func() {
			defer wait.Done()
			select {
			case limit <- struct{}{}:
				defer func() { <-limit }()
				results[i].value, results[i].err = job(ctx, entry)
			case <-ctx.Done():
				results[i].err = ctx.Err()
			}
		}()
	}
	wait.Wait()
	return results
}

func discoverCopies(workspace string) ([]string, error) {
	var copies []string
	skip := map[string]bool{"node_modules": true, "target": true, "build": true, "dist": true}
	err := filepath.WalkDir(workspace, func(path string, info fs.DirEntry, err error) error {
		if err != nil {
			if path == workspace {
				return err
			}
			return filepath.SkipDir
		}
		if !info.IsDir() {
			return nil
		}
		if path != workspace && (strings.HasPrefix(info.Name(), ".") || skip[info.Name()]) {
			return filepath.SkipDir
		}
		if _, err := os.Stat(filepath.Join(path, ".svn", "wc.db")); err == nil {
			copies = append(copies, path)
			return filepath.SkipDir
		}
		relative, err := filepath.Rel(workspace, path)
		if err != nil {
			return err
		}
		if strings.Count(filepath.ToSlash(relative), "/") >= 2 {
			return filepath.SkipDir
		}
		return nil
	})
	return copies, err
}

func (s svnClient) readSource(ctx context.Context, location string) (source, error) {
	location = strings.TrimSpace(location)
	parsed, _ := url.Parse(location)
	remote := false
	if parsed != nil {
		switch parsed.Scheme {
		case "file", "http", "https", "svn", "svn+ssh":
			remote = true
			if _, hasPassword := parsed.User.Password(); hasPassword {
				return source{}, fmt.Errorf("请使用已有的 SVN 凭据，连接地址只填写仓库 URL")
			}
		}
	}
	if !remote {
		resolved, err := filepath.Abs(location)
		if err != nil {
			return source{}, err
		}
		if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
			return source{}, fmt.Errorf("工作副本目录不存在：%s", resolved)
		}
		location = resolved
	}
	data, err := s.run(ctx, "info", "--xml", "--", location+"@")
	if err != nil {
		return source{}, err
	}
	var info struct {
		Entry struct {
			Kind     string `xml:"kind,attr"`
			URL      string `xml:"url"`
			Relative string `xml:"relative-url"`
			Root     string `xml:"repository>root"`
			UUID     string `xml:"repository>uuid"`
		} `xml:"entry"`
	}
	if err := xml.Unmarshal(data, &info); err != nil {
		return source{}, err
	}
	entry := info.Entry
	if entry.Kind != "dir" {
		return source{}, fmt.Errorf("请选择 SVN 工作副本目录或仓库目录 URL")
	}
	scope, err := url.PathUnescape(strings.TrimPrefix(entry.Relative, "^"))
	if err != nil {
		return source{}, err
	}
	scope = "/" + strings.Trim(scope, "/")
	item := source{id: location, name: filepath.Base(location), location: location,
		local: location, url: entry.URL, root: entry.Root, scope: scope, uuid: entry.UUID}
	if remote {
		item.id, item.location, item.local = entry.URL, entry.URL, ""
		item.name = scope[strings.LastIndex(scope, "/")+1:]
		if item.name == "" {
			item.name = entry.URL
		}
	}
	return item, nil
}

func (s svnClient) logs(ctx context.Context, src source, cursor int) (logPage, error) {
	if cursor == 0 {
		return logPage{}, nil
	}
	from := "HEAD"
	if cursor > 0 {
		from = strconv.Itoa(cursor)
	}
	data, err := s.run(ctx, "log", "--xml", "--verbose", "--stop-on-copy", "--limit", strconv.Itoa(logLimit),
		"-r", from+":1", "--", src.url+"@HEAD")
	if err != nil {
		return logPage{}, err
	}
	var tree struct {
		Entries []struct {
			Revision int    `xml:"revision,attr"`
			Date     string `xml:"date"`
			Author   string `xml:"author"`
			Message  string `xml:"msg"`
			Paths    []struct {
				Path   string `xml:",chardata"`
				Action string `xml:"action,attr"`
				Kind   string `xml:"kind,attr"`
			} `xml:"paths>path"`
		} `xml:"logentry"`
	}
	if err := xml.Unmarshal(data, &tree); err != nil {
		return logPage{}, err
	}
	var page logPage
	for _, entry := range tree.Entries {
		item := commit{id: fmt.Sprintf("%s:%d", src.uuid, entry.Revision), uuid: src.uuid,
			revision: entry.Revision, date: entry.Date, author: entry.Author, message: entry.Message,
			sources: []string{src.id}}
		for _, path := range entry.Paths {
			item.paths = append(item.paths, changedPath{path: path.Path, status: path.Action, kind: path.Kind})
		}
		page.commits = append(page.commits, item)
	}
	if len(page.commits) == logLimit {
		page.next = max(0, page.commits[len(page.commits)-1].revision-1)
	}
	return page, nil
}

func inScope(path, scope string) bool {
	return scope == "/" || path == scope || strings.HasPrefix(path, scope+"/")
}

func (s svnClient) localChanges(ctx context.Context, src source) ([]changedPath, error) {
	data, err := s.run(ctx, "status", "--xml", "--ignore-externals", "--", src.local+"@")
	if err != nil {
		return nil, err
	}
	var tree struct {
		Targets []struct {
			Entries []struct {
				Path   string `xml:"path,attr"`
				Status struct {
					Item     string `xml:"item,attr"`
					Props    string `xml:"props,attr"`
					Revision string `xml:"revision,attr"`
					Conflict bool   `xml:"tree-conflicted,attr"`
				} `xml:"wc-status"`
			} `xml:"entry"`
		} `xml:"target"`
	}
	if err := xml.Unmarshal(data, &tree); err != nil {
		return nil, err
	}
	var changes []changedPath
	var absentPaths []string
	for _, target := range tree.Targets {
		for _, item := range target.Entries {
			status := item.Status.Item
			switch {
			case item.Status.Conflict:
				status = "conflicted"
			case status == "external" || status == "ignored":
				continue
			case status == "normal" || status == "none":
				if item.Status.Props == "none" || item.Status.Props == "normal" {
					continue
				}
				status = "properties"
			}
			full := item.Path
			if !filepath.IsAbs(full) {
				full = filepath.Join(src.local, full)
			}
			relative, err := filepath.Rel(src.local, full)
			if err != nil {
				return nil, err
			}
			kind := ""
			if item.Status.Item == "deleted" || item.Status.Item == "missing" {
				absentPaths = append(absentPaths, full)
			} else if info, err := os.Lstat(full); err == nil {
				kind = "file"
				if info.IsDir() {
					kind = "dir"
				}
			}
			changes = append(changes, changedPath{filepath.ToSlash(relative), status, kind, item.Status.Revision})
		}
	}
	if len(absentPaths) != 0 {
		kinds := s.localKinds(ctx, absentPaths)
		for i := range changes {
			if changes[i].kind == "" {
				path := filepath.Join(src.local, filepath.FromSlash(changes[i].path))
				changes[i].kind = kinds[path]
			}
		}
	}
	return changes, nil
}

func (s svnClient) localKinds(ctx context.Context, paths []string) map[string]string {
	kinds := make(map[string]string, len(paths))
	for batch := range slices.Chunk(paths, 64) {
		args := []string{"--xml", "--depth", "empty", "--"}
		for _, path := range batch {
			args = append(args, path+"@")
		}
		data, err := s.run(ctx, "info", args...)
		if err != nil {
			continue
		}
		var info struct {
			Entries []struct {
				Path string `xml:"path,attr"`
				Kind string `xml:"kind,attr"`
			} `xml:"entry"`
		}
		if xml.Unmarshal(data, &info) != nil {
			continue
		}
		for _, entry := range info.Entries {
			if path, err := filepath.Abs(entry.Path); err == nil {
				kinds[path] = entry.Kind
			}
		}
	}
	return kinds
}
