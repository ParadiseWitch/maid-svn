# maid-svn

把多个 SVN 工作副本和仓库放在一起查看。支持 Go 终端界面和本地网页。

## 安装

Windows PowerShell

```powershell
irm https://raw.githubusercontent.com/ParadiseWitch/maid-svn/main/install.ps1 | iex
```

macOS 或 Linux

```sh
curl -fsSL https://raw.githubusercontent.com/ParadiseWitch/maid-svn/main/install.sh | bash
```

安装脚本下载对应平台的 GitHub Release，校验 SHA-256 后安装。Windows 默认安装到 `%LOCALAPPDATA%\Programs\maid-svn` 并将其加入用户 PATH。macOS 和 Linux 默认安装到 `~/.local/bin`。

需安装 SVN 命令行工具。Windows 可以使用 TortoiseSVN 安装包中的 SVN 命令行组件。

## 使用

在包含 SVN 工作副本的目录运行：

```text
maid-svn
maid-svn web
maid-svn version
maid-svn update
```

- `maid-svn --workspace <目录>` 指定工作区。`maid-svn web --workspace <目录>` 启动同一工作区的网页。
- 网页绑定到 `127.0.0.1`，默认打开浏览器。可以用 `--port` 指定端口，用 `--no-browser` 只启动服务。
- 提交跨仓库按时间排序，同一仓库的同一版本去重。多选提交后，同文件集中显示合并差异。本地修改按工作副本汇总。
- `1`–`4` 聚焦来源、提交、文件、差异。`-` 折叠，`+` 展开，`z` 最大化或恢复。
- `/` 筛选当前面板。`T` 在文件面板切换树形和列表，在差异面板切换并排和内联。`w` 切换差异代码换行。
- `r` 刷新，`c` 打开提交记录，`e` 打开外部编辑器，`?` 打开帮助，`q` 退出。可用 `--editor` 指定编辑器。

### Review

在终端的差异面板移动到代码行，按 `m` 写评论，`Ctrl+S` 保存。评论跟随工作区保存到本机。

按 `Shift+↑/↓`、拖动鼠标或 `Shift+点击` 可选择连续的差异行，再按 `m` 为整段代码写一条评论。并排视图按选区起点所在的一侧记录行号，`Esc` 取消选择。行号旁的 `⚑` 表示该行有已保存的评论。

按 `M` 打开评论列表。使用方向键或 `j/k` 选择，`e` 编辑，`d` 删除，Enter 跳回差异，`y` 复制当前评论。按 `a` 将全部待归档评论合成一份 Markdown 并复制到剪贴板，方便发给 Agent。Tab 切换待归档和已归档评论。

## 构建和发布

```sh
go test ./...
go build -o maid-svn .
```

推送 `vX.Y.Z` 标签触发 Release workflow，为 Windows、macOS 和 Linux 构建 amd64、arm64 版本并上传校验清单。`maid-svn update --check` 可检查新版本。
