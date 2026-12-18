"use strict";

const $ = (id) => document.getElementById(id);
const sortText = new Intl.Collator("zh-CN", { numeric: true, sensitivity: "base" });
const calendar = new Intl.DateTimeFormat("zh-CN", { dateStyle: "full" });
const clock = new Intl.DateTimeFormat("zh-CN", { hour: "2-digit", minute: "2-digit" });
const statuses = {
  A: ["A", "新增"], D: ["D", "删除"], R: ["R", "替换"], M: ["M", "修改"],
  added: ["A", "新增"], deleted: ["D", "删除"], modified: ["M", "修改"],
  replaced: ["R", "替换"], missing: ["!", "缺失"], conflicted: ["!", "冲突"],
  unversioned: ["?", "未版本化"], properties: ["P", "属性修改"],
  obstructed: ["!", "工作副本路径受阻"], incomplete: ["!", "工作副本不完整"],
};

const state = {
  mode: "history",
  fileView: "tree",
  openFolders: { history: new Map(), local: new Map() },
  sources: new Map(),
  manual: new Map(),
  disabled: new Set(),
  commits: new Map(),
  cursors: {},
  logErrors: {},
  local: {},
  selected: new Set(),
  file: null,
  anchor: null,
  visible: [],
  logBusy: false,
  localBusy: false,
  logVersion: 0,
  localVersion: 0,
  diffVersion: 0,
  workspace: "",
  startup: true,
  commitKeys: [],
  hunk: -1,
};

function node(tag, cls, value) {
  const element = document.createElement(tag);
  if (cls) element.className = cls;
  if (value !== undefined) element.textContent = value;
  return element;
}

function empty(title, detail) {
  const box = node("div", "empty");
  box.append(node("strong", "", title));
  if (detail) box.append(node("p", "", detail));
  return box;
}

async function api(path, data = {}) {
  const response = await fetch(`/api/${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(data),
  });
  const result = await response.json();
  if (!response.ok) throw new Error(result.error || `请求失败（${response.status}）`);
  return result;
}

function settingsKey() {
  return `svn-workbench:${state.workspace}`;
}

function persist() {
  localStorage.setItem(settingsKey(), JSON.stringify({
    manual: [...state.manual.values()], disabled: [...state.disabled], fileView: state.fileView,
  }));
}

function activeSources() {
  return [...state.sources.values()].filter((source) => !state.disabled.has(source.id));
}

function setIssues(id, errors, kind) {
  const region = $(id);
  const entries = Object.entries(errors);
  region.hidden = !entries.length;
  region.replaceChildren();
  if (!entries.length) return;
  const list = node("details");
  const certificate = entries.some(([, error]) => error.includes("E230001"));
  const authentication = entries.some(([, error]) => error.includes("E215004"));
  const forbidden = entries.some(([, error]) => error.includes("E175013"));
  const reason = certificate ? "含 SVN 证书错误" :
    authentication ? "含 SVN 身份验证错误" : forbidden ? "仓库拒绝访问" : "";
  list.append(node("summary", "", reason
    ? `${entries.length} 个来源读取失败（${reason}）`
    : `${entries.length} 个来源${kind}读取失败`));
  const details = entries.map(([key, error]) =>
    `${state.sources.get(key)?.name || key}\n${error}`);
  list.append(node("div", "issue-detail", details.join("\n\n")));
  region.append(list);
}

function renderSources() {
  const list = $("source-list");
  list.replaceChildren();
  const sources = [...state.sources.values()].sort((a, b) => sortText.compare(a.name, b.name));
  for (const source of sources) {
    const row = node("div", "source-row");
    const label = node("label");
    const check = node("input");
    check.type = "checkbox";
    check.checked = !state.disabled.has(source.id);
    check.setAttribute("aria-label", source.name);
    const text = node("span", "", source.name);
    text.title = source.location;
    check.addEventListener("change", () => {
      if (check.checked) state.disabled.delete(source.id);
      else state.disabled.add(source.id);
      changeSources();
    });
    label.append(check, text);
    row.append(label);
    if (state.manual.has(source.id)) {
      const remove = node("button", "icon-button", "×");
      remove.type = "button";
      remove.title = `移除 ${source.name}`;
      remove.setAttribute("aria-label", remove.title);
      remove.addEventListener("click", () => {
        state.manual.delete(source.id);
        state.sources.delete(source.id);
        state.disabled.delete(source.id);
        changeSources();
      });
      row.append(remove);
    }
    list.append(row);
  }
  if (!sources.length) list.append(empty(state.startup ? "正在查找工作副本" : "暂无 SVN 来源"));
  const count = activeSources().length;
  $("source-count").textContent = `${count} / ${sources.length}`;
  $("all-sources").checked = count > 0 && count === sources.length;
  $("all-sources").indeterminate = count > 0 && count < sources.length;
  $("all-sources").disabled = !sources.length;
}

function changeSources() {
  persist();
  renderSources();
  refresh();
}

async function addSource(location) {
  const source = await api("source", { location });
  if (!state.sources.has(source.id)) state.manual.set(source.id, location);
  state.sources.set(source.id, source);
  state.disabled.delete(source.id);
}

function resetHistory() {
  state.commits.clear();
  state.selected.clear();
  state.anchor = null;
  state.logErrors = {};
  state.cursors = Object.fromEntries(activeSources().map((source) => [source.id, "HEAD"]));
}

function mergeCommits(rows) {
  for (const row of rows) {
    const latest = state.commits.get(row.id);
    if (!latest) {
      state.commits.set(row.id, row);
    } else {
      latest.sourceNames = [...new Set([...latest.sourceNames, ...row.sourceNames])];
      const unique = new Map(latest.changes.map((item) => [item.path, item]));
      for (const item of row.changes) unique.set(item.path, item);
      latest.changes = [...unique.values()];
    }
  }
}

async function loadHistory(reset = false) {
  if (reset) resetHistory();
  const version = ++state.logVersion;
  const cursors = state.cursors;
  state.logBusy = Object.values(cursors).some((cursor) => cursor);
  if (reset) $("commits").scrollTop = 0;
  renderHistory();
  if (state.mode === "history") renderFiles();
  if (!state.logBusy) return;
  try {
    const result = await api("log", { cursors });
    if (version !== state.logVersion) return;
    for (const [key, value] of Object.entries(result)) {
      if (value.error) {
        state.logErrors[key] = value.error;
        state.cursors[key] = 0;
      } else {
        state.cursors[key] = value.next;
        mergeCommits(value.rows);
      }
    }
  } catch (error) {
    if (version !== state.logVersion) return;
    state.logErrors["提交记录"] = error.message;
  }
  if (version !== state.logVersion) return;
  state.logBusy = false;
  renderHistory();
  if (state.mode === "history") renderFiles();
}

function sortedCommits() {
  return [...state.commits.values()].sort((a, b) =>
    b.date.localeCompare(a.date) || b.revision - a.revision || a.uuid.localeCompare(b.uuid));
}

function renderHistory() {
  const filter = $("search").value.trim().toLowerCase();
  const rows = sortedCommits().filter((row) => !filter ||
    `r${row.revision} ${row.author} ${row.message} ${row.sourceNames.join(" ")}`.toLowerCase().includes(filter));
  state.visible = rows.map((row) => row.id);
  const list = $("commits");
  const priorFocus = list.contains(document.activeElement) ? document.activeElement.dataset.commit : null;
  list.replaceChildren();
  $("history-count").textContent = rows.length ? `${rows.length} 条` : "";
  $("more").hidden = !Object.values(state.cursors).some(Boolean);
  $("more").disabled = state.logBusy;
  $("selection-hint").textContent = state.selected.size ? `已选 ${state.selected.size} 条提交` : "Ctrl 多选 · Shift 连选";
  setIssues("history-issues", state.logErrors, "日志");
  if (!rows.length) {
    const title = state.logBusy || state.startup ? "正在读取提交记录" :
      filter ? "没有匹配的提交" : Object.keys(state.logErrors).length ? "暂无可显示的提交" : "暂无提交记录";
    list.append(empty(title, activeSources().length || state.startup ? "" : "勾选或添加一个 SVN 来源。"));
    return;
  }
  let day = "";
  for (const row of rows) {
    const date = row.date ? new Date(row.date) : null;
    const label = date ? calendar.format(date) : "日期未知";
    if (label !== day) {
      list.append(node("div", "date-group", label));
      day = label;
    }
    const card = node("div", "commit");
    const select = node("input");
    select.type = "checkbox";
    select.checked = state.selected.has(row.id);
    select.setAttribute("aria-label", `选择 r${row.revision} · ${row.sourceNames.join("、")}`);
    select.dataset.commit = `checkbox:${row.id}`;
    select.addEventListener("click", (event) => selectCommit(row.id, event.shiftKey, true));
    const button = node("button", "commit-button");
    button.type = "button";
    button.title = row.message;
    button.dataset.commit = `button:${row.id}`;
    button.setAttribute("aria-pressed", String(select.checked));
    button.addEventListener("click", (event) => selectCommit(row.id, event.shiftKey, event.ctrlKey || event.metaKey));
    const head = node("span", "commit-head");
    head.append(node("strong", "", `r${row.revision}`), node("span", "commit-message", row.message || "无提交说明"));
    const meta = node("span", "commit-meta");
    meta.append(node("span", "", row.author || "未知作者"), node("span", "commit-sources", row.sourceNames.join(" · ")));
    if (date) {
      const time = node("time", "", clock.format(date));
      time.dateTime = row.date;
      meta.append(time);
    }
    button.append(head, meta);
    card.append(select, button);
    list.append(card);
    if (priorFocus === select.dataset.commit) select.focus({ preventScroll: true });
    if (priorFocus === button.dataset.commit) button.focus({ preventScroll: true });
  }
}

function selectCommit(id, range, toggle) {
  const start = state.visible.indexOf(state.anchor);
  if (range && start >= 0) {
    const stop = state.visible.indexOf(id);
    if (!toggle) state.selected.clear();
    for (const item of state.visible.slice(Math.min(start, stop), Math.max(start, stop) + 1)) {
      state.selected.add(item);
    }
  } else {
    if (!toggle) state.selected.clear();
    if (toggle && state.selected.has(id)) state.selected.delete(id);
    else state.selected.add(id);
    state.anchor = id;
  }
  renderHistory();
  renderFiles();
}

async function loadLocal() {
  const version = ++state.localVersion;
  const ids = activeSources().filter((source) => source.local).map((source) => source.id);
  state.local = {};
  state.localBusy = ids.length > 0;
  if (state.mode === "local") renderFiles();
  try {
    if (ids.length) {
      const result = await api("status", { ids });
      if (version === state.localVersion) state.local = result;
    }
  } catch (error) {
    if (version === state.localVersion) state.local = { "本地修改": { error: error.message } };
  }
  if (version !== state.localVersion) return;
  state.localBusy = false;
  const count = Object.values(state.local).flat().filter((item) => item.status && item.status !== "unversioned").length;
  $("local-count").hidden = !count;
  $("local-count").textContent = count;
  if (state.mode === "local") renderFiles();
}

function historyFiles() {
  const rows = [...state.selected].map((id) => state.commits.get(id))
    .sort((a, b) => a.revision - b.revision);
  const files = new Map();
  const last = new Map();
  for (const row of rows) {
    const prior = last.get(row.uuid);
    const group = prior?.end === row.revision - 1 ? prior : { start: row.revision };
    group.end = row.revision;
    last.set(row.uuid, group);
    for (const change of row.changes) {
      const key = `${row.uuid}:${change.path}`;
      const owners = change.sources.map((id) => state.sources.get(id));
      const source = owners.find((owner) => row.sourceNames.includes(owner.name)) || owners[0];
      const item = files.get(key) || {
        key, path: change.path, display: historyDisplayPath(change.path, source.scope), source,
        directory: change.kind === "dir", ranges: [], group: null,
      };
      item.status = combinedStatus(item.status, change.status);
      item.directory = change.kind === "dir";
      if (item.group === group.start) {
        item.ranges.at(-1)[1] = row.revision;
      } else {
        item.group = group.start;
        item.ranges.push([row.revision - 1, row.revision, row.revision]);
      }
      files.set(key, item);
    }
  }
  return [...files.values()];
}

function historyDisplayPath(path, scope) {
  if (path.startsWith(`${scope}/`)) return path.slice(scope.length + 1);
  return path === scope ? path.split("/").pop() : path.replace(/^\//, "");
}

function combinedStatus(before, after) {
  if (before === "A" && after === "M") return "A";
  if (before === "D" && after === "A") return "R";
  return after;
}

function localFiles() {
  const entries = [];
  let count = 0;
  let unversioned = 0;
  const issues = {};
  for (const [id, changes] of Object.entries(state.local)) {
    if (changes.error) {
      issues[id] = changes.error;
      continue;
    }
    const source = state.sources.get(id);
    for (const change of changes) {
      if (change.status === "unversioned") {
        unversioned++;
        if (!$("show-unversioned").checked) continue;
      } else {
        count++;
      }
      entries.push({ ...change, key: `${id}:${change.path}`, display: change.path, source });
    }
  }
  setIssues("local-issues", issues, "本地状态");
  $("unversioned-count").textContent = unversioned ? `(${unversioned})` : "";
  $("files-subtitle").textContent = state.localBusy ? "正在读取工作副本" : `${count} 项版本化变更`;
  return entries;
}

function fileTree(entries) {
  const roots = new Map();
  const multipleRepos = new Set(activeSources().map((source) => source.uuid)).size > 1;
  for (const entry of entries) {
    const local = state.mode === "local";
    const root = entry.source.name;
    const group = entry.source.id;
    const label = multipleRepos && !local ? `${root} · ${entry.source.uuid.slice(0, 6)}` : root;
    if (!roots.has(group)) roots.set(group, { label, groups: new Map(), files: [], size: 0 });
    let branch = roots.get(group);
    branch.size++;
    const { name, folders } = fileDisplay(entry);
    for (const folder of folders) {
      if (!branch.groups.has(folder)) {
        branch.groups.set(folder, { label: folder, groups: new Map(), files: [], size: 0 });
      }
      branch = branch.groups.get(folder);
      branch.size++;
    }
    branch.files.push({ ...entry, name });
  }
  return roots;
}

function fileDisplay(file) {
  const folders = file.display.split("/").filter(Boolean);
  const name = folders.pop() || (state.mode === "local" ? "工作副本根目录" : "仓库根目录");
  return { name, folders };
}

function renderFileButton(file, name, directory) {
  const button = node("button", directory ? "file file-list-row" : "file");
  const [mark, label] = statuses[file.status] || ["·", file.status];
  button.type = "button";
  button.title = `${file.source.name} · ${file.path} · ${label}`;
  button.dataset.file = file.key;
  button.setAttribute("aria-pressed", String(state.file?.key === file.key));
  const fileName = node("span", "file-name", name);
  const status = node("span", `file-status ${file.status}`, mark);
  status.setAttribute("aria-label", label);
  button.append(status);
  if (directory) {
    const text = node("span", "file-list-label");
    text.append(fileName, node("span", "file-directory", directory));
    button.append(text);
  } else {
    button.append(fileName);
  }
  button.addEventListener("click", () => selectFile(file, button));
  return button;
}

function renderTree(roots) {
  const fragment = document.createDocumentFragment();
  function renderBranch(branch, path) {
    const group = node("details");
    group.dataset.branch = JSON.stringify(path);
    group.open = state.openFolders[state.mode].get(group.dataset.branch) ?? (path.length <= 2 || branch.size <= 3);
    const summary = node("summary", "folder");
    summary.append(node("span", "folder-name", branch.label), node("span", "folder-count", branch.size));
    summary.title = branch.label;
    const children = node("div", "tree-children");
    const groups = [...branch.groups.values()].sort((a, b) => sortText.compare(a.label, b.label));
    groups.forEach((child) => children.append(renderBranch(child, [...path, child.label])));
    branch.files.sort((a, b) => sortText.compare(a.name, b.name));
    for (const file of branch.files) {
      children.append(renderFileButton(file, file.name));
    }
    group.append(summary, children);
    return group;
  }
  const branches = [...roots].sort(([, a], [, b]) => sortText.compare(a.label, b.label));
  branches.forEach(([id, branch]) => fragment.append(renderBranch(branch, [id])));
  return fragment;
}

function renderFileList(entries) {
  const fragment = document.createDocumentFragment();
  const sorted = [...entries].sort((a, b) =>
    sortText.compare(a.source.name, b.source.name) || sortText.compare(a.display, b.display));
  for (const file of sorted) {
    const { name, folders } = fileDisplay(file);
    fragment.append(renderFileButton(file, name, [file.source.name, ...folders].join(" / ")));
  }
  return fragment;
}

function saveFolderState() {
  const folders = [...$("file-tree").querySelectorAll("details")];
  if (folders.length) {
    state.openFolders[state.mode] = new Map(folders.map((folder) => [folder.dataset.branch, folder.open]));
  }
}

function clearFile() {
  if (state.file) state.diffVersion++;
  state.file = null;
  $("diff-title").textContent = "文件差异";
  $("diff-path").textContent = "";
  $("diff-content").replaceChildren(empty("选择一个文件", "文件的修改会在这里并排显示。"));
  $("diff-nav").hidden = true;
}

function renderFiles() {
  const local = state.mode === "local";
  $("files-title").textContent = local ? "本地修改" : "变更文件";
  $("local-tools").hidden = !local;
  if (!local) $("local-issues").hidden = true;
  const entries = local ? localFiles() : historyFiles();
  if (!local) {
    $("files-subtitle").textContent = state.selected.size ? `${state.selected.size} 条提交 · ${entries.length} 项变更` : "";
  }
  const panel = $("file-tree");
  const treeView = state.fileView === "tree";
  for (const button of document.querySelectorAll("[data-file-view]")) {
    button.setAttribute("aria-pressed", String(button.dataset.fileView === state.fileView));
  }
  saveFolderState();
  panel.setAttribute("aria-label", treeView ? "按目录排列的文件" : "变更文件列表");
  panel.replaceChildren(treeView ? renderTree(fileTree(entries)) : renderFileList(entries));
  const branches = [...panel.querySelectorAll("details")];
  $("expand-files").hidden = !branches.length;
  $("expand-files").textContent = branches.every((branch) => branch.open) ? "折叠全部" : "展开全部";
  $("file-tools").hidden = !local && !branches.length;
  const current = entries.find((item) => item.key === state.file?.key);
  if (!current) clearFile();
  else if (JSON.stringify(current.ranges) !== JSON.stringify(state.file.ranges)) selectFile(current);
  if (entries.length) return;
  const title = local && state.localBusy ? "正在扫描本地修改" : local ? "暂无可显示的本地修改" :
    state.selected.size ? "选定提交没有范围内的文件" : "选择提交查看变更";
  panel.append(empty(title, local || state.selected.size ? "" : "可勾选多条提交查看汇总。"));
}

async function selectFile(file, button) {
  state.file = file;
  const version = ++state.diffVersion;
  for (const item of $("file-tree").querySelectorAll(".file")) {
    item.setAttribute("aria-pressed", String(item.dataset.file === file.key));
  }
  $("diff-title").textContent = button?.querySelector(".file-name").textContent || file.path.split("/").pop() || file.path;
  $("diff-path").textContent = file.path;
  $("diff-path").title = file.path;
  $("diff-nav").hidden = true;
  $("diff-content").replaceChildren(empty("正在读取差异"));
  try {
    const result = await api("diff", {
      id: file.source.id, mode: state.mode, path: file.path, ranges: file.ranges,
      directory: file.directory, status: file.status, revision: file.revision,
    });
    if (version === state.diffVersion) renderDiff(result.sections);
  } catch (error) {
    if (version === state.diffVersion) $("diff-content").replaceChildren(empty("差异读取失败", error.message));
  }
}

function renderDiff(sections) {
  const content = $("diff-content");
  const fragment = document.createDocumentFragment();
  let count = 0;
  for (const section of sections) {
    const card = node("article", "diff-section");
    card.append(node("h3", "diff-section-title", section.label));
    const sideLabels = node("div", "diff-label");
    sideLabels.append(node("span", "", section.before), node("span", "", section.after));
    card.append(sideLabels);
    for (const hunk of section.hunks) {
      count++;
      card.append(node("div", "hunk-label", hunk.label));
      for (const [before, after, type] of hunk.rows) {
        const row = node("div", `diff-row ${type}`);
        for (const side of [before, after]) {
          const cell = node("div", side ? "diff-cell" : "diff-cell blank");
          if (side) cell.append(node("span", "line-number", side[0]), node("code", "", side[1]));
          row.append(cell);
        }
        card.append(row);
      }
    }
    if (section.notes.length) card.append(node("pre", "diff-note", section.notes.join("\n")));
    else if (!section.hunks.length) card.append(node("p", "diff-note", "两个版本的文本内容相同。"));
    fragment.append(card);
  }
  content.replaceChildren(fragment);
  content.scrollTop = 0;
  $("diff-nav").hidden = count < 2;
  state.hunk = -1;
}

function moveHunk(step) {
  const hunks = [...$("diff-content").querySelectorAll(".hunk-label")];
  if (!hunks.length) return;
  hunks[state.hunk]?.classList.remove("current");
  state.hunk = Math.max(0, Math.min(hunks.length - 1, state.hunk + step));
  hunks[state.hunk].classList.add("current");
  hunks[state.hunk].scrollIntoView({ block: "start" });
}

function switchMode(mode) {
  if (state.mode === mode) return;
  saveFolderState();
  state.mode = mode;
  $("layout").dataset.mode = mode;
  $("timeline").hidden = mode !== "history";
  for (const button of document.querySelectorAll(".tabs button")) {
    button.classList.toggle("active", button.dataset.mode === mode);
    button.setAttribute("aria-pressed", String(button.dataset.mode === mode));
  }
  $("file-tree").replaceChildren();
  clearFile();
  renderFiles();
}

function refresh() {
  clearFile();
  loadHistory(true);
  loadLocal();
}

async function init() {
  renderSources();
  renderHistory();
  renderFiles();
  try {
    const data = await api("workspace");
    state.workspace = data.workspace;
    $("workspace").textContent = data.workspace;
    $("workspace").title = data.workspace;
    for (const source of data.sources) state.sources.set(source.id, source);
    const saved = JSON.parse(localStorage.getItem(settingsKey()) || "{}");
    state.disabled = new Set(saved.disabled);
    state.fileView = saved.fileView === "list" ? "list" : "tree";
    state.startup = false;
    renderSources();
    refresh();
    const restored = await Promise.allSettled((saved.manual || []).map(async (location) => {
      const source = await api("source", { location });
      state.manual.set(source.id, location);
      state.sources.set(source.id, source);
      return source;
    }));
    const issues = data.errors.map((item) => [item.location, item.error]);
    restored.forEach((result, index) => {
      if (result.status === "rejected") issues.push([saved.manual[index], result.reason.message]);
    });
    if (restored.some((item) => item.status === "fulfilled")) {
      renderSources();
      refresh();
    }
    if (issues.length) {
      $("source-list").append(node("div", "issue-detail", issues.map(([key, value]) => `${key}\n${value}`).join("\n\n")));
    }
  } catch (error) {
    state.startup = false;
    $("workspace").textContent = "工作区读取失败";
    $("source-list").replaceChildren(empty("工作区读取失败", error.message));
  }
}

for (const button of document.querySelectorAll(".tabs button")) {
  button.addEventListener("click", () => switchMode(button.dataset.mode));
}
for (const button of document.querySelectorAll("[data-file-view]")) {
  button.addEventListener("click", () => {
    if (button.dataset.fileView === state.fileView) return;
    state.fileView = button.dataset.fileView;
    if (state.workspace) persist();
    renderFiles();
  });
}
$("refresh").addEventListener("click", refresh);
$("search").addEventListener("input", renderHistory);
$("more").addEventListener("click", () => loadHistory());
$("previous").addEventListener("click", () => moveHunk(-1));
$("next").addEventListener("click", () => moveHunk(1));
$("show-unversioned").addEventListener("change", renderFiles);
$("expand-files").addEventListener("click", (event) => {
  const branches = [...$("file-tree").querySelectorAll("details")];
  const expand = !branches.every((branch) => branch.open);
  branches.forEach((branch) => { branch.open = expand; });
  event.target.textContent = expand ? "折叠全部" : "展开全部";
});
$("all-sources").addEventListener("change", (event) => {
  state.disabled = new Set(event.target.checked ? [] : state.sources.keys());
  changeSources();
});
$("add-source").addEventListener("click", () => {
  $("source-error").hidden = true;
  $("source-dialog").showModal();
  $("location").focus();
});
for (const id of ["close-source", "cancel-source"]) {
  $(id).addEventListener("click", () => $("source-dialog").close());
}
$("source-form").addEventListener("submit", async (event) => {
  event.preventDefault();
  const submit = $("save-source");
  submit.disabled = true;
  $("source-error").hidden = true;
  try {
    const locations = [...new Set($("location").value.split(/\r?\n/).map((line) => line.trim()).filter(Boolean))];
    const results = await Promise.allSettled(locations.map(addSource));
    const errors = results.flatMap((result, index) => result.status === "rejected"
      ? [{ location: locations[index], message: result.reason.message }] : []);
    if (results.some((result) => result.status === "fulfilled")) changeSources();
    if (errors.length) {
      $("source-error").textContent = errors.map(({ location, message }) => `${location}\n${message}`).join("\n\n");
      $("source-error").hidden = false;
      $("location").value = errors.map(({ location }) => location).join("\n");
    } else {
      $("source-dialog").close();
      event.target.reset();
    }
  } finally {
    submit.disabled = false;
  }
});
init();
