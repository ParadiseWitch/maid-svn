package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

const projectRepository = "ParadiseWitch/maid-svn"
const releaseLimit = 80 * 1024 * 1024

var releaseTag = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)

func releaseAsset() string {
	name := "maid-svn-" + runtime.GOOS + "-" + runtime.GOARCH
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return name
}

func releaseResponse(ctx context.Context, method, url string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "maid-svn/"+version)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, err
	}
	if response.StatusCode != http.StatusOK {
		response.Body.Close()
		return nil, fmt.Errorf("GitHub 返回 %s", response.Status)
	}
	return response, nil
}

func latestTag(ctx context.Context) (string, error) {
	response, err := releaseResponse(ctx, http.MethodHead, "https://github.com/"+projectRepository+"/releases/latest")
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	location := response.Request.URL
	tag, ok := strings.CutPrefix(location.Path, "/"+projectRepository+"/releases/tag/")
	if location.Host != "github.com" || !ok || !releaseTag.MatchString(tag) {
		return "", fmt.Errorf("GitHub 未返回有效的发布版本")
	}
	return tag, nil
}

func checksumFor(manifest, asset string) (string, error) {
	for _, line := range strings.Split(manifest, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && strings.TrimPrefix(fields[1], "*") == asset {
			if decoded, err := hex.DecodeString(fields[0]); err == nil && len(decoded) == sha256.Size {
				return strings.ToLower(fields[0]), nil
			}
		}
	}
	return "", fmt.Errorf("发布清单没有 %s 的有效 SHA-256", asset)
}

func downloadVerified(dst io.Writer, src io.Reader, expected string) error {
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(dst, hash), io.LimitReader(src, releaseLimit+1))
	if err != nil {
		return err
	}
	if size == 0 || size > releaseLimit {
		return fmt.Errorf("下载大小无效")
	}
	if hex.EncodeToString(hash.Sum(nil)) != expected {
		return fmt.Errorf("下载文件的 SHA-256 校验失败")
	}
	return nil
}

func updateCommand(ctx context.Context, check bool) error {
	tag, err := latestTag(ctx)
	if err != nil {
		return err
	}
	if tag == version {
		fmt.Printf("maid-svn %s 已是最新版本。\n", version)
		return nil
	}
	if check {
		fmt.Printf("当前版本 %s，最新版本 %s。\n", version, tag)
		return nil
	}
	if version == "dev" {
		return fmt.Errorf("开发构建请使用安装脚本安装 %s 后再自更新", tag)
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	executable, err = filepath.EvalSymlinks(executable)
	if err != nil {
		return err
	}
	dir := filepath.Dir(executable)
	asset := releaseAsset()
	base := fmt.Sprintf("https://github.com/%s/releases/download/%s/", projectRepository, tag)
	manifest, err := releaseResponse(ctx, http.MethodGet, base+"checksums.txt")
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(manifest.Body, 65_536))
	manifest.Body.Close()
	if err != nil {
		return err
	}
	expected, err := checksumFor(string(data), asset)
	if err != nil {
		return err
	}
	response, err := releaseResponse(ctx, http.MethodGet, base+asset)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	staged, err := os.CreateTemp(dir, ".maid-svn-update-*")
	if err != nil {
		return err
	}
	defer os.Remove(staged.Name())
	err = downloadVerified(staged, response.Body, expected)
	closeErr := staged.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Chmod(staged.Name(), 0755); err != nil {
		return err
	}
	if err := replaceExecutable(staged.Name(), executable); err != nil {
		return err
	}
	fmt.Printf("maid-svn 已从 %s 更新到 %s。\n", version, tag)
	return nil
}

func replaceExecutable(staged, executable string) error {
	if runtime.GOOS != "windows" {
		return os.Rename(staged, executable)
	}
	backup := executable + ".previous"
	if err := os.Remove(backup); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(executable, backup); err != nil {
		return err
	}
	if err := os.Rename(staged, executable); err != nil {
		if rollback := os.Rename(backup, executable); rollback != nil {
			return fmt.Errorf("无法替换程序：%w；原程序保留在 %s", err, backup)
		}
		return err
	}
	os.Remove(backup) // Windows can retain the running image until this process exits.
	return nil
}
