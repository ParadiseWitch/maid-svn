package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type profile struct {
	Manual     []string `json:"manual"`
	Disabled   []string `json:"disabled"`
	Folded     []string `json:"folded"`
	List       bool     `json:"list"`
	DiffInline bool     `json:"diffInline,omitempty"`
	DiffWrap   bool     `json:"diffWrap,omitempty"`
}

func settingsPath() string {
	dir := os.Getenv("LOCALAPPDATA")
	if dir == "" {
		dir, _ = os.UserConfigDir()
	}
	return filepath.Join(dir, "maid-svn", "go-tui.json")
}

func loadProfiles(path string) (map[string]profile, error) {
	profiles := map[string]profile{}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) && path == settingsPath() {
		data, err = os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(path)), "svn-workbench", "go-tui.json"))
	}
	if os.IsNotExist(err) {
		return profiles, nil
	}
	if err != nil {
		return profiles, err
	}
	err = json.Unmarshal(data, &profiles)
	if profiles == nil {
		profiles = map[string]profile{}
	}
	return profiles, err
}

func saveProfiles(path string, profiles map[string]profile) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(profiles, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0600)
}

type fileEntry struct {
	key string
	fileChange
}

func selectedChanges(commits map[string]commit, chosen map[string]bool, sources []source) map[string]fileEntry {
	var selected []commit
	for key := range chosen {
		selected = append(selected, commits[key])
	}
	slices.SortFunc(selected, func(a, b commit) int { return a.revision - b.revision })
	type run struct{ last, start int }
	groups := map[string]run{}
	files := map[string]fileEntry{}
	for _, row := range selected {
		group := groups[row.uuid]
		if group.last == 0 || group.last+1 != row.revision {
			group.start = row.revision
		}
		group.last = row.revision
		groups[row.uuid] = group
		for _, change := range row.paths {
			var owner source
			for _, candidate := range sources {
				if candidate.uuid != row.uuid {
					continue
				}
				matches := inScope(change.path, candidate.scope) ||
					(change.kind == "dir" && change.status != "M" && inScope(candidate.scope, change.path))
				if matches && len(candidate.scope) > len(owner.scope) {
					owner = candidate
				}
			}
			if owner.id == "" {
				continue
			}
			key := row.uuid + ":" + change.path
			file, exists := files[key]
			if !exists {
				display := strings.TrimPrefix(change.path, strings.TrimSuffix(owner.scope, "/")+"/")
				file = fileEntry{key, fileChange{source: owner, changedPath: change, display: strings.TrimPrefix(display, "/")}}
			}
			file.kind = change.kind
			switch {
			case file.status == "D" && change.status == "A":
				file.status = "R"
			case (file.status == "A" || file.status == "R") && change.status == "M":
			default:
				file.status = change.status
			}
			if file.group == group.start {
				file.ranges[len(file.ranges)-1].end = row.revision
			} else {
				file.ranges = append(file.ranges, revisionRange{base: row.revision - 1, first: row.revision, end: row.revision})
				file.group = group.start
			}
			files[key] = file
		}
	}
	return files
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

var version = "dev"

func run(args []string) error {
	command := "tui"
	if len(args) > 0 {
		switch args[0] {
		case "web", "update", "version":
			command, args = args[0], args[1:]
		case "--version", "-version":
			fmt.Println("maid-svn", version)
			return nil
		}
	}
	if command == "version" {
		fmt.Println("maid-svn", version)
		return nil
	}
	if command == "update" {
		flags := flag.NewFlagSet("maid-svn update", flag.ContinueOnError)
		check := flags.Bool("check", false, "只检查新版本")
		if err := flags.Parse(args); err != nil {
			if err == flag.ErrHelp {
				return nil
			}
			return err
		}
		if flags.NArg() != 0 {
			return fmt.Errorf("未知参数：%s", flags.Arg(0))
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		return updateCommand(ctx, *check)
	}
	flags := flag.NewFlagSet("maid-svn", flag.ContinueOnError)
	flags.Usage = func() {
		fmt.Fprintln(flags.Output(), "maid-svn [参数] | maid-svn web | maid-svn update | maid-svn version")
		flags.PrintDefaults()
	}
	workspace := flags.String("workspace", ".", "包含 SVN 工作副本的目录")
	config := flags.String("svn-config-dir", "", "SVN 配置目录")
	editor := flags.String("editor", "nvim", "外部编辑器的可执行文件或路径")
	port, noBrowser := 8765, false
	if command == "web" {
		flags.IntVar(&port, "port", port, "本机网页服务端口")
		flags.BoolVar(&noBrowser, "no-browser", false, "启动服务后通过地址手动打开网页")
	}
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("未知参数：%s", flags.Arg(0))
	}
	root, err := filepath.Abs(*workspace)
	if err != nil {
		return err
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return fmt.Errorf("工作区目录不存在：%s", root)
	}
	client, err := newSVN(*config)
	if err != nil {
		return err
	}
	if command == "web" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
		defer cancel()
		return runWeb(ctx, client, root, port, !noBrowser)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	view := newViewer(ctx, root, settingsPath(), client)
	view.editor = *editor
	_, err = tea.NewProgram(view, tea.WithContext(ctx), tea.WithAltScreen(), tea.WithMouseCellMotion()).Run()
	return err
}
