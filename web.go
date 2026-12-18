package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"
)

//go:embed web/index.html web/style.css web/app.js
var webAssets embed.FS

type webWorkbench struct {
	svn       svnClient
	workspace string
	address   string
	sources   sync.Map
}

type webRequest struct {
	Location  string
	Cursors   map[string]json.RawMessage
	IDs       []string
	ID        string
	Mode      string
	Path      string
	Status    string
	Revision  string
	Directory bool
	Ranges    [][3]int
}

type webIssue struct {
	Location string `json:"location"`
	Error    string `json:"error"`
}

type webSource struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Location string `json:"location"`
	UUID     string `json:"uuid"`
	Scope    string `json:"scope"`
	Local    bool   `json:"local"`
}

type webChange struct {
	Path      string   `json:"path"`
	Status    string   `json:"status"`
	Kind      string   `json:"kind"`
	Sources   []string `json:"sources,omitempty"`
	Directory bool     `json:"directory"`
	Revision  string   `json:"revision"`
}

type webLogEntry struct {
	ID          string      `json:"id"`
	UUID        string      `json:"uuid"`
	Revision    int         `json:"revision"`
	Date        string      `json:"date"`
	Author      string      `json:"author"`
	Message     string      `json:"message"`
	SourceNames []string    `json:"sourceNames"`
	Changes     []webChange `json:"changes"`
}

func (w *webWorkbench) register(item source) webSource {
	w.sources.Store(item.id, item)
	return webSource{item.id, item.name, item.location, item.uuid, item.scope, item.local != ""}
}

func (w *webWorkbench) lookup(key string) (source, error) {
	item, ok := w.sources.Load(key)
	if !ok {
		return source{}, fmt.Errorf("找不到 SVN 来源：%s", key)
	}
	return item.(source), nil
}

func (w *webWorkbench) serve(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "no-store")
	response.Header().Set("X-Content-Type-Options", "nosniff")
	response.Header().Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'")
	origin := request.Header.Get("Origin")
	if request.Host != w.address || (origin != "" && origin != "http://"+w.address) {
		http.Error(response, "只接受本机页面请求", http.StatusForbidden)
		return
	}
	if request.Method == http.MethodGet {
		switch request.URL.Path {
		case "/favicon.ico":
			response.WriteHeader(http.StatusNoContent)
			return
		case "/", "/app.js", "/style.css":
			name, contentType := "index.html", "text/html"
			if request.URL.Path == "/app.js" {
				name, contentType = "app.js", "text/javascript"
			} else if request.URL.Path == "/style.css" {
				name, contentType = "style.css", "text/css"
			}
			content, err := webAssets.ReadFile("web/" + name)
			if err == nil {
				response.Header().Set("Content-Type", contentType+"; charset=utf-8")
				response.Write(content)
				return
			}
		}
		http.NotFound(response, request)
		return
	}
	media, _, _ := mime.ParseMediaType(request.Header.Get("Content-Type"))
	if request.Method != http.MethodPost || media != "application/json" {
		http.Error(response, "需要 JSON POST 请求", http.StatusForbidden)
		return
	}
	response.Header().Set("Content-Type", "application/json; charset=utf-8")
	var body webRequest
	var payload any
	err := json.NewDecoder(http.MaxBytesReader(response, request.Body, 262_144)).Decode(&body)
	if err == nil {
		payload, err = w.read(request.Context(), request.URL.Path, body)
	}
	if err != nil {
		response.WriteHeader(http.StatusBadRequest)
		payload = map[string]string{"error": err.Error()}
	}
	json.NewEncoder(response).Encode(payload)
}

func (w *webWorkbench) read(ctx context.Context, endpoint string, body webRequest) (any, error) {
	switch endpoint {
	case "/api/workspace":
		copies, err := discoverCopies(w.workspace)
		if err != nil {
			return nil, err
		}
		sources, issues := []webSource{}, []webIssue{}
		for i, result := range probeAll(ctx, copies, w.svn.readSource) {
			if result.err != nil {
				issues = append(issues, webIssue{copies[i], result.err.Error()})
			} else {
				sources = append(sources, w.register(result.value))
			}
		}
		return map[string]any{"workspace": w.workspace, "sources": sources, "errors": issues}, nil
	case "/api/source":
		item, err := w.svn.readSource(ctx, body.Location)
		if err != nil {
			return nil, err
		}
		return w.register(item), nil
	case "/api/log":
		return w.log(ctx, body.Cursors)
	case "/api/status":
		found := make([]source, 0, len(body.IDs))
		for _, key := range body.IDs {
			item, err := w.lookup(key)
			if err != nil || item.local == "" {
				return nil, fmt.Errorf("找不到工作副本：%s", key)
			}
			found = append(found, item)
		}
		data := make(map[string]any, len(found))
		for i, result := range probeAll(ctx, found, w.svn.localChanges) {
			if result.err != nil {
				data[found[i].id] = map[string]string{"error": result.err.Error()}
				continue
			}
			changes := make([]webChange, 0, len(result.value))
			for _, change := range result.value {
				changes = append(changes, webChange{Path: change.path, Status: change.status, Kind: change.kind,
					Directory: change.kind == "dir", Revision: change.base})
			}
			data[found[i].id] = changes
		}
		return data, nil
	case "/api/diff":
		return w.diff(ctx, body)
	default:
		return nil, fmt.Errorf("未知操作")
	}
}

func (w *webWorkbench) log(ctx context.Context, cursors map[string]json.RawMessage) (map[string]any, error) {
	var requests []logRequest
	var scopes []source
	for key, raw := range cursors {
		item, err := w.lookup(key)
		if err != nil {
			return nil, err
		}
		var cursor int
		if string(raw) == `"HEAD"` {
			cursor = -1
		} else if err := json.Unmarshal(raw, &cursor); err != nil || cursor < 0 {
			return nil, fmt.Errorf("版本游标无效")
		}
		requests = append(requests, logRequest{item, cursor})
		scopes = append(scopes, item)
	}
	pages := probeAll(ctx, requests, func(ctx context.Context, request logRequest) (logPage, error) {
		return w.svn.logs(ctx, request.src, request.cursor)
	})
	result := make(map[string]any, len(requests))
	for i, page := range pages {
		src := requests[i].src
		if page.err != nil {
			result[src.id] = map[string]string{"error": page.err.Error()}
			continue
		}
		rows := make([]webLogEntry, 0, len(page.value.commits))
		for _, row := range page.value.commits {
			changes := make([]webChange, 0, len(row.paths))
			for _, change := range row.paths {
				var owners []string
				for _, scope := range scopes {
					if scope.uuid == row.uuid && (inScope(change.path, scope.scope) ||
						(change.kind == "dir" && change.status != "M" && inScope(scope.scope, change.path))) {
						owners = append(owners, scope.id)
					}
				}
				if len(owners) != 0 {
					changes = append(changes, webChange{Path: change.path, Status: change.status, Kind: change.kind, Sources: owners})
				}
			}
			rows = append(rows, webLogEntry{row.id, row.uuid, row.revision, row.date, row.author, row.message, []string{src.name}, changes})
		}
		result[src.id] = map[string]any{"rows": rows, "next": page.value.next}
	}
	return result, nil
}

func (w *webWorkbench) diff(ctx context.Context, body webRequest) (any, error) {
	src, err := w.lookup(body.ID)
	if err != nil {
		return nil, err
	}
	file := fileChange{source: src, changedPath: changedPath{path: body.Path, status: body.Status, kind: "file", base: body.Revision}}
	if body.Directory {
		file.kind = "dir"
	}
	var view diffView
	switch body.Mode {
	case "history":
		if !path.IsAbs(body.Path) || path.Clean(body.Path) != body.Path ||
			!(inScope(body.Path, src.scope) || (body.Directory && inScope(src.scope, body.Path))) {
			return nil, fmt.Errorf("仓库路径不在所选来源内")
		}
		previousEnd := 0
		for _, item := range body.Ranges {
			base, end, first := item[0], item[1], item[2]
			if base < previousEnd || first <= base || end < first {
				return nil, fmt.Errorf("版本范围无效")
			}
			file.ranges = append(file.ranges, revisionRange{base: base, first: first, end: end})
			previousEnd = end
		}
		if len(file.ranges) == 0 {
			return nil, fmt.Errorf("请选择要比较的版本")
		}
		view, err = w.svn.historyDiff(ctx, file)
	case "local":
		if src.local == "" || !filepath.IsLocal(filepath.FromSlash(body.Path)) {
			return nil, fmt.Errorf("文件不在工作副本内")
		}
		view, err = w.svn.localDiff(ctx, file)
	default:
		return nil, fmt.Errorf("未知差异类型")
	}
	if err != nil {
		return nil, err
	}
	hunks := make([]any, 0, len(view.hunks))
	cell := func(line diffLine) any {
		if line.number == 0 {
			return nil
		}
		return [2]any{line.number, line.text}
	}
	kinds := map[byte]string{'=': "equal", '~': "replace", '-': "delete", '+': "insert"}
	for _, hunk := range view.hunks {
		rows := make([][3]any, 0, len(hunk.rows))
		for _, pair := range hunk.rows {
			rows = append(rows, [3]any{cell(pair.left), cell(pair.right), kinds[pair.kind]})
		}
		hunks = append(hunks, map[string]any{"label": hunk.title, "rows": rows})
	}
	return map[string]any{"sections": []any{map[string]any{
		"label": view.title, "before": view.before, "after": view.after, "hunks": hunks, "notes": append([]string{}, view.notes...),
	}}}, nil
}

func runWeb(ctx context.Context, client svnClient, workspace string, port int, browser bool) error {
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil && port == 8765 {
		listener, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		return err
	}
	address := listener.Addr().String()
	workbench := &webWorkbench{svn: client, workspace: workspace, address: address}
	server := &http.Server{Handler: http.HandlerFunc(workbench.serve),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, IdleTimeout: 30 * time.Second}
	stop := context.AfterFunc(ctx, func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		server.Shutdown(shutdown)
	})
	defer stop()
	url := "http://" + address
	fmt.Printf("maid-svn · %s\n", url)
	if browser {
		if err := openBrowser(url); err != nil {
			fmt.Printf("请在浏览器中打开 %s\n", url)
		}
	}
	if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func openBrowser(url string) error {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		command = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url)
	case "darwin":
		command = exec.Command("open", url)
	default:
		command = exec.Command("xdg-open", url)
	}
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}
