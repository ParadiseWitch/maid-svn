package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/pmezard/go-difflib/difflib"
	"golang.org/x/text/encoding/simplifiedchinese"
)

const maxDiffLines = 16000

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@`)

type revisionRange struct{ base, first, end int }

type fileChange struct {
	source source
	changedPath
	display string
	ranges  []revisionRange
	group   int
}

type diffLine struct {
	number int
	text   string
}
type diffPair struct {
	left, right diffLine
	kind        byte
}
type diffHunk struct {
	title, section string
	rows           []diffPair
}
type diffView struct {
	title, before, after string
	hunks                []diffHunk
	notes                []string
}

func textBytes(raw []byte) string {
	if utf8.Valid(raw) {
		return strings.TrimPrefix(string(raw), "\uFEFF")
	}
	if decoded, err := simplifiedchinese.GBK.NewDecoder().Bytes(raw); err == nil {
		return string(decoded)
	}
	return strings.ToValidUTF8(string(raw), "�")
}

func splitLines(raw []byte) ([]string, bool) {
	var text string
	switch {
	case bytes.HasPrefix(raw, []byte{0xff, 0xfe}) || bytes.HasPrefix(raw, []byte{0xfe, 0xff}):
		var order binary.ByteOrder = binary.LittleEndian
		if raw[0] == 0xfe {
			order = binary.BigEndian
		}
		words := make([]uint16, (len(raw)-2)/2)
		for i := range words {
			words[i] = order.Uint16(raw[2+i*2:])
		}
		text = string(utf16.Decode(words))
	case bytes.IndexByte(raw, 0) >= 0:
		return nil, false
	default:
		text = textBytes(raw)
	}
	lines := strings.SplitAfter(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines, len(lines) <= maxDiffLines
}

func alignRows(left, right []diffLine, equal bool) []diffPair {
	rows := make([]diffPair, max(len(left), len(right)))
	for index := range rows {
		row := &rows[index]
		if index < len(left) {
			row.left = left[index]
		}
		if index < len(right) {
			row.right = right[index]
		}
		switch {
		case equal:
			row.kind = '='
		case row.left.number == 0:
			row.kind = '+'
		case row.right.number == 0:
			row.kind = '-'
		default:
			row.kind = '~'
		}
	}
	return rows
}

func parsePatch(patch string) diffView {
	if strings.Count(patch, "\n") > maxDiffLines {
		return diffView{notes: []string{"差异超过 16,000 行，已跳过预览。"}}
	}
	view := diffView{}
	var removed, added []diffLine
	left, right := 0, 0
	inHunk := false
	flush := func() {
		if len(removed)+len(added) > 0 {
			hunk := &view.hunks[len(view.hunks)-1]
			hunk.rows = append(hunk.rows, alignRows(removed, added, false)...)
		}
		removed, added = removed[:0], added[:0]
	}
	for _, line := range strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n") {
		if match := hunkHeader.FindStringSubmatch(line); match != nil {
			flush()
			left, _ = strconv.Atoi(match[1])
			right, _ = strconv.Atoi(match[2])
			view.hunks = append(view.hunks, diffHunk{title: line})
			inHunk = true
			continue
		}
		switch {
		case strings.HasPrefix(line, "Property changes on:"), strings.HasPrefix(line, "Cannot display:"),
			strings.HasPrefix(line, "Binary files"):
			flush()
			inHunk = false
			view.notes = append(view.notes, line)
		case inHunk && strings.HasPrefix(line, "-"):
			removed = append(removed, diffLine{left, line[1:]})
			left++
		case inHunk && strings.HasPrefix(line, "+"):
			added = append(added, diffLine{right, line[1:]})
			right++
		case inHunk && strings.HasPrefix(line, " "):
			flush()
			hunk := &view.hunks[len(view.hunks)-1]
			hunk.rows = append(hunk.rows, diffPair{diffLine{left, line[1:]}, diffLine{right, line[1:]}, '='})
			left, right = left+1, right+1
		case strings.HasPrefix(line, "\\ No newline"):
			view.notes = append(view.notes, line)
		case !inHunk && len(view.notes) > 0 && line != "":
			view.notes = append(view.notes, line)
		}
	}
	flush()
	return view
}

func diffLines(before, after []string) []diffHunk {
	makeLines := func(lines []string, start, end int) []diffLine {
		result := make([]diffLine, 0, end-start)
		for i := start; i < end; i++ {
			result = append(result, diffLine{i + 1, strings.TrimRight(lines[i], "\r\n")})
		}
		return result
	}
	var hunks []diffHunk
	for _, group := range difflib.NewMatcher(before, after).GetGroupedOpCodes(3) {
		hunk := diffHunk{title: fmt.Sprintf("第 %d 行 / 第 %d 行", group[0].I1+1, group[0].J1+1)}
		for _, op := range group {
			hunk.rows = append(hunk.rows, alignRows(makeLines(before, op.I1, op.I2),
				makeLines(after, op.J1, op.J2), op.Tag == 'e')...)
		}
		hunks = append(hunks, hunk)
	}
	return hunks
}

func absent(err error) bool {
	message := err.Error()
	return strings.Contains(message, "160013:") || strings.Contains(message, "155010:")
}

func (s svnClient) patch(ctx context.Context, location string, args ...string) (diffView, error) {
	options := []string{"--internal-diff", "--show-copies-as-adds", "--depth", "empty"}
	data, err := s.run(ctx, "diff", append(append(options, args...), "--", location)...)
	if err != nil {
		return diffView{}, err
	}
	return parsePatch(textBytes(data)), nil
}

func (s svnClient) remotePatch(ctx context.Context, location string, base, end int) (diffView, error) {
	for _, peg := range []int{end, base} {
		view, err := s.patch(ctx, fmt.Sprintf("%s@%d", location, peg), "-r", fmt.Sprintf("%d:%d", base, end))
		if err == nil || !absent(err) {
			return view, err
		}
	}
	return diffView{}, nil
}

func (s svnClient) remoteLines(ctx context.Context, location string, rev int) ([]string, bool, error) {
	if rev == 0 {
		return nil, true, nil
	}
	data, err := s.run(ctx, "cat", "--ignore-keywords", "-r", strconv.Itoa(rev), "--", fmt.Sprintf("%s@%d", location, rev))
	if err != nil {
		if absent(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	lines, text := splitLines(data)
	return lines, text, nil
}

func applySelected(current, before, after []string) ([]string, bool) {
	if slices.Equal(current, before) {
		return after, true
	}
	matches := difflib.NewMatcherWithJunk(before, current, false, nil).GetMatchingBlocks()
	type edit struct {
		start, end  int
		replacement []string
	}
	var edits []edit
	for _, op := range difflib.NewMatcherWithJunk(before, after, false, nil).GetOpCodes() {
		if op.Tag == 'e' {
			continue
		}
		position := -1
		for _, match := range matches {
			if match.Size == 0 || match.A > op.I1 || op.I2 > match.A+match.Size {
				continue
			}
			candidate := match.B + op.I1 - match.A
			if position != -1 && position != candidate {
				return nil, false
			}
			position = candidate
		}
		if position < 0 {
			return nil, false
		}
		edits = append(edits, edit{position, position + op.I2 - op.I1, after[op.J1:op.J2]})
	}
	merged := slices.Clone(current)
	for i := len(edits) - 1; i >= 0; i-- {
		edit := edits[i]
		merged = slices.Replace(merged, edit.start, edit.end, edit.replacement...)
	}
	return merged, true
}

func (s svnClient) combinedText(ctx context.Context, location string, ranges []revisionRange) ([]diffHunk, bool, error) {
	original, text, err := s.remoteLines(ctx, location, ranges[0].base)
	if err != nil || !text {
		return nil, false, err
	}
	current := original
	for i, revisions := range ranges {
		before := original
		if i > 0 {
			before, text, err = s.remoteLines(ctx, location, revisions.base)
			if err != nil || !text {
				return nil, false, err
			}
		}
		after, text, err := s.remoteLines(ctx, location, revisions.end)
		if err != nil || !text {
			return nil, false, err
		}
		var ok bool
		current, ok = applySelected(current, before, after)
		if !ok {
			return nil, false, nil
		}
	}
	return diffLines(original, current), true, nil
}

func (file fileChange) repositoryURL() (string, error) {
	location, err := url.Parse(file.source.root)
	if err != nil {
		return "", err
	}
	location.Path = strings.TrimSuffix(location.Path, "/") + file.path
	location.RawPath = ""
	return location.String(), nil
}

func (s svnClient) historyDiff(ctx context.Context, file fileChange) (diffView, error) {
	remote, err := file.repositoryURL()
	if err != nil {
		return diffView{}, err
	}
	ranges := file.ranges
	base, end := ranges[0].base, ranges[len(ranges)-1].end
	labels := make([]string, 0, len(ranges))
	for _, revisions := range ranges {
		label := fmt.Sprintf("r%d", revisions.first)
		if revisions.first != revisions.end {
			label += fmt.Sprintf("–r%d", revisions.end)
		}
		labels = append(labels, label)
	}
	title := strings.Join(labels, "、")
	gapChanged := false
	for i := 1; i < len(ranges); i++ {
		gap, err := s.remotePatch(ctx, remote, ranges[i-1].end, ranges[i].base)
		if err != nil {
			return diffView{}, err
		}
		if len(gap.hunks)+len(gap.notes) != 0 {
			gapChanged = true
			break
		}
	}
	if !gapChanged {
		view, err := s.remotePatch(ctx, remote, base, end)
		view.title, view.before, view.after = title, fmt.Sprintf("r%d", base), fmt.Sprintf("r%d", end)
		return view, err
	}
	view := diffView{title: title, before: fmt.Sprintf("r%d", base), after: "合并结果"}
	var original []diffHunk
	for i, revisions := range ranges {
		part, err := s.remotePatch(ctx, remote, revisions.base, revisions.end)
		if err != nil {
			return diffView{}, err
		}
		for _, hunk := range part.hunks {
			hunk.section = labels[i]
			hunk.title = labels[i] + " · " + hunk.title
			original = append(original, hunk)
		}
		for _, note := range part.notes {
			view.notes = append(view.notes, labels[i]+" · "+note)
		}
	}
	if file.kind != "dir" {
		if hunks, ok, err := s.combinedText(ctx, remote, ranges); ok || err != nil {
			view.hunks = hunks
			return view, err
		}
	}
	view.before, view.after, view.hunks = "修改前", "所选改动", original
	view.notes = append([]string{"涉及重叠行或非文本内容，以下保留各选中版本的原始差异。"}, view.notes...)
	return view, nil
}

func (s svnClient) localDiff(ctx context.Context, file fileChange) (diffView, error) {
	location := filepath.Join(file.source.local, filepath.FromSlash(file.path))
	var view diffView
	switch file.status {
	case "unversioned":
		if file.kind == "dir" {
			view.notes = []string{"未纳入版本控制的目录。"}
			break
		}
		resolved, err := filepath.EvalSymlinks(location)
		if err != nil {
			return view, err
		}
		relative, err := filepath.Rel(file.source.local, resolved)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return view, fmt.Errorf("此文件指向工作副本之外")
		}
		stream, err := os.Open(resolved)
		if err != nil {
			return view, err
		}
		defer stream.Close()
		raw, err := io.ReadAll(io.LimitReader(stream, 4_000_001))
		if err != nil {
			return view, err
		}
		if lines, text := splitLines(raw); len(raw) <= 4_000_000 && text {
			view.hunks = diffLines(nil, lines)
		} else {
			view.notes = []string{"文件为二进制内容或超过预览大小。"}
		}
	case "missing":
		raw, err := s.run(ctx, "cat", "-r", "BASE", "--", location+"@")
		if err == nil {
			if lines, text := splitLines(raw); text {
				view.hunks = diffLines(lines, nil)
				break
			}
		} else if !absent(err) && !strings.Contains(err.Error(), "E200005") {
			return view, err
		}
		view.notes = []string{"工作副本缺少此路径。"}
	default:
		var err error
		view, err = s.patch(ctx, location)
		if err != nil {
			return view, err
		}
	}
	view.title, view.before, view.after = "本地修改", "BASE", "工作副本"
	if file.base != "" && file.base != "-1" {
		view.before += " · r" + file.base
	}
	return view, nil
}
