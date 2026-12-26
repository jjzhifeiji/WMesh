import { FolderOutlined, FileOutlined } from "@ant-design/icons";
import { App, Button, Dropdown, Empty, Input, Space, Tree, Typography, type MenuProps, type TreeDataNode } from "antd";
import { useEffect, useEffectEvent, useMemo, useRef, useState, type DragEvent, type CSSProperties, type KeyboardEvent, type MouseEvent, type PointerEvent, type ReactNode } from "react";
import { flushSync } from "react-dom";
import { errorMessage } from "@/shared/api/client";
import { weldKindLabel, WELD_SINGLE } from "@/features/templates/projectKinds";
import { fsBlockedOf, FS_BATCH_MAX, useCopyFSNode, useCreateFSFolder, useDeleteFSNode, useDeleteFSNodes, useFS, useMoveFSNode, useRenameFSNode, type AssetKind, type FSNode } from "./api";

const none: FSNode[] = [];

function rootLabel(n: FSNode) {
  if (n.treeLevel === "factory") return "厂级";
  if (n.treeLevel === "personal") return n.ownerName ? `个人级 · ${n.ownerName}` : "个人级";
  return "平台级";
}

export function fsNodeTitle(n: FSNode) {
  if (!n.parentId) return rootLabel(n);
  // 文件的节点名只是目录内的唯一键，撞名时带编号或停在旧名，显示用资产名
  return (n.nodeKind === "file" && n.asset?.name) || n.name || "未命名";
}

/** 树上把各人的个人根收进这个分组；只是显示，不是真实目录，不能选中或放东西。 */
const PERSONAL_GROUP_KEY = "group:personal";

export function isPersonalRoot(n: FSNode) {
  return !n.parentId && n.nodeKind === "folder" && n.treeLevel === "personal";
}

/** 分组下面的用户节点只写名字；路径和文件夹下拉仍用 fsNodeTitle。 */
export function fsPersonalRootName(n: FSNode) {
  return n.ownerName || "未命名";
}

const ROOT_ORDER: Record<FSNode["treeLevel"], number> = { platform: 0, factory: 1, personal: 2 };

/** 一级目录固定平台级、厂级、个人级，不依赖接口返回顺序。 */
export function byRootLevel(a: FSNode, b: FSNode) {
  return ROOT_ORDER[a.treeLevel] - ROOT_ORDER[b.treeLevel];
}

export function byPersonalRootName(a: FSNode, b: FSNode) {
  return fsPersonalRootName(a).localeCompare(fsPersonalRootName(b), "zh");
}

/** 展开到某文件夹要打开的树节点：自身、各级上级，个人树再加分组。 */
function folderPathKeys(id: string, byId: Map<string, FSNode>) {
  const ids: string[] = [];
  const seen = new Set<string>();
  let cur = byId.get(id);
  while (cur && !seen.has(cur.id)) {
    seen.add(cur.id);
    ids.push(cur.id);
    if (isPersonalRoot(cur)) ids.push(PERSONAL_GROUP_KEY);
    cur = cur.parentId ? byId.get(cur.parentId) : undefined;
  }
  return ids;
}

/** 每个文件夹内部的节点数，下级文件夹和文件都算，含更深一层。 */
function innerCounts(nodes: FSNode[]) {
  const byParent = new Map<string, FSNode[]>();
  for (const n of nodes) {
    if (!n.parentId) continue;
    const list = byParent.get(n.parentId);
    if (list) list.push(n);
    else byParent.set(n.parentId, [n]);
  }
  const count = new Map<string, number>();
  const walk = (id: string): number => {
    const cached = count.get(id);
    if (cached != null) return cached;
    const kids = byParent.get(id) ?? [];
    let total = 0;
    for (const kid of kids) total += 1 + (kid.nodeKind === "folder" ? walk(kid.id) : 0);
    count.set(id, total);
    return total;
  };
  for (const n of nodes) if (n.nodeKind === "folder") walk(n.id);
  return count;
}

/** 每个文件夹里面的文件数，含更深各层；批量删除的确认框拿它报数。 */
function innerFileCounts(nodes: FSNode[]) {
  const byParent = new Map<string, FSNode[]>();
  for (const n of nodes) {
    if (!n.parentId) continue;
    const list = byParent.get(n.parentId);
    if (list) list.push(n);
    else byParent.set(n.parentId, [n]);
  }
  const count = new Map<string, number>();
  const walk = (id: string): number => {
    const cached = count.get(id);
    if (cached != null) return cached;
    let total = 0;
    for (const kid of byParent.get(id) ?? []) total += kid.nodeKind === "folder" ? walk(kid.id) : 1;
    count.set(id, total);
    return total;
  };
  for (const n of nodes) if (n.nodeKind === "folder") walk(n.id);
  return count;
}

const NO_SEL: ReadonlySet<string> = new Set();

export function fsFolderPath(n: FSNode, byId: Map<string, FSNode>) {
  const parts: string[] = [];
  const seen = new Set<string>();
  let cur: FSNode | undefined = n;
  while (cur && !seen.has(cur.id)) {
    seen.add(cur.id);
    parts.unshift(fsNodeTitle(cur));
    cur = cur.parentId ? byId.get(cur.parentId) : undefined;
  }
  return parts.join(" / ");
}

function matchesFSSearch(n: FSNode, needle: string, weld: string, kind: string) {
  if (n.nodeKind !== "file") return false;
  if (kind !== "all" && (n.asset?.templateId ?? "") !== kind) return false;
  if (weld !== "all" && (n.asset?.weldKind || WELD_SINGLE) !== weld) return false;
  if (!needle) return true;
  const hay = [fsNodeTitle(n), n.asset?.name ?? "", n.asset?.code ?? "", weldKindLabel(n.asset?.weldKind || "")].join("\n").toLowerCase();
  return hay.includes(needle);
}

export function fsFolderOptions(nodes: FSNode[], allow?: (n: FSNode) => boolean) {
  const byId = new Map(nodes.map((n) => [n.id, n]));
  return nodes
    .filter((n) => n.nodeKind === "folder" && (!allow || allow(n)))
    .map((n) => ({ value: n.id, label: fsFolderPath(n, byId) }))
    .sort((a, b) => a.label.localeCompare(b.label, "zh"));
}

function sameTree(a: FSNode, b: FSNode) {
  return a.treeLevel === b.treeLevel && (a.ownerId ?? "") === (b.ownerId ?? "");
}

function isAncestor(id: string, ofId: string, byId: Map<string, FSNode>) {
  const seen = new Set<string>();
  let cur = byId.get(ofId);
  while (cur && !seen.has(cur.id)) {
    if (cur.id === id) return true;
    seen.add(cur.id);
    cur = cur.parentId ? byId.get(cur.parentId) : undefined;
  }
  return false;
}

function canMoveInto(src: FSNode, dest: FSNode, byId: Map<string, FSNode>, canWrite: (n: FSNode) => boolean) {
  if (dest.nodeKind !== "folder" || !src.parentId || src.id === dest.id || src.parentId === dest.id) return false;
  if (!sameTree(src, dest) || !canWrite(src) || !canWrite(dest)) return false;
  return src.nodeKind !== "folder" || !isAncestor(src.id, dest.id, byId);
}

function canCopyNode(n: FSNode) {
  // 工艺树和工程树都能复制；加密工艺不能复制，和服务端口径一致。
  if (!n.parentId) return false;
  if (n.nodeKind === "file" && n.asset && n.asset.kind === "process" && !n.asset.copyable) return false;
  return true;
}

function canCopyInto(src: FSNode, dest: FSNode, byId: Map<string, FSNode>) {
  if (dest.nodeKind !== "folder" || !src.parentId || src.id === dest.id) return false;
  if (src.assetKind !== dest.assetKind) return false;
  if (sameTree(src, dest)) return src.nodeKind !== "folder" || !isAncestor(src.id, dest.id, byId);
  return src.treeLevel === "platform" && dest.treeLevel === "factory";
}

const TREE_W_KEY = "wmesh.fs.treeWidth";
const TREE_W_MIN = 200;
const TREE_W_MAX = 600;

// 树栏宽度拖过就记在本浏览器里；没拖过或读不到用样式默认宽度。
function readTreeWidth() {
  try {
    const w = Number(localStorage.getItem(TREE_W_KEY));
    return w >= TREE_W_MIN && w <= TREE_W_MAX ? w : null;
  } catch {
    return null;
  }
}

function saveTreeWidth(w: number | null) {
  try {
    if (w === null) localStorage.removeItem(TREE_W_KEY);
    else localStorage.setItem(TREE_W_KEY, String(w));
  } catch {
    // 存不下就只管这一次。
  }
}

function TreeTitle({
  n,
  label,
  count,
  dragging,
  over,
  canDrag,
  onDragStart,
  onDragOver,
  onDrop,
}: {
  n: FSNode;
  label?: string;
  count: number;
  dragging: boolean;
  over: boolean;
  canDrag: boolean;
  onDragStart: (e: DragEvent) => void;
  onDragOver: (e: DragEvent) => void;
  onDrop: (e: DragEvent) => void;
}) {
  return (
    <span
      className={`fs-tree-title${over ? " is-drop" : ""}${dragging ? " is-drag" : ""}`}
      data-fs-id={n.id}
      draggable={canDrag}
      onDragStart={onDragStart}
      onDragOver={onDragOver}
      onDrop={onDrop}
    >
      <FolderOutlined />
      <span className="fs-tree-name">{label ?? fsNodeTitle(n)}</span>
      <span className="fs-tree-count">{count}</span>
    </span>
  );
}

export function ProcessExplorer({
  kind = "process",
  noun = "工艺",
  writable,
  canCreateFile,
  onNewProcess,
  onSelectFile,
  selectedAssetId,
  listRow,
  detail,
  query = "",
  weldFilter = "all",
  kindFilter = "all",
}: {
  kind?: AssetKind;
  noun?: string;
  writable: (n: FSNode) => boolean;
  canCreateFile?: (n: FSNode) => boolean;
  onNewProcess: (parent: FSNode) => void;
  onSelectFile: (n: FSNode | null) => void;
  selectedAssetId: string | null;
  listRow: (n: FSNode) => ReactNode;
  detail: ReactNode;
  query?: string;
  weldFilter?: string;
  kindFilter?: string; // 按工艺种类筛；all 不筛
}) {
  const { message, modal } = App.useApp();
  const q = useFS(kind);
  const nodes = q.data ?? none;
  // 一次都没拉到才算失败；拉到过再失败就继续显示旧目录。
  const failed = q.isError && !q.data;
  const mkdir = useCreateFSFolder();
  const rename = useRenameFSNode();
  const move = useMoveFSNode();
  const copy = useCopyFSNode();
  const remove = useDeleteFSNode();
  const removeMany = useDeleteFSNodes();
  const [pickedId, setPickedId] = useState<string | null>(null);
  const [listFocusId, setListFocusId] = useState<string | null>(null);
  // 列表里选中的全部行；只选一行时和 listFocusId 是同一行，多选时 listFocusId 是最后点到的那行。
  const [selIds, setSelIds] = useState<ReadonlySet<string>>(NO_SEL);
  // Shift 连选的起点。
  const anchorId = useRef<string | null>(null);
  const [clipId, setClipId] = useState<string | null>(null);
  const [expandedKeys, setExpandedKeys] = useState<string[]>([]);
  const expandInited = useRef(false);
  const treeColRef = useRef<HTMLDivElement>(null);
  const treeBodyRef = useRef<HTMLDivElement>(null);
  const [treeW, setTreeW] = useState<number | null>(readTreeWidth);
  const [resizing, setResizing] = useState(false);
  const [listMenu, setListMenu] = useState<MenuProps["items"]>([]);
  const [treeMenu, setTreeMenu] = useState<MenuProps["items"]>([]);
  const [dragId, setDragId] = useState<string | null>(null);
  const [overId, setOverId] = useState<string | null>(null);
  const didDrag = useRef(false);

  const byId = useMemo(() => new Map(nodes.map((n) => [n.id, n])), [nodes]);
  const folderCounts = useMemo(() => innerCounts(nodes), [nodes]);
  const roots = useMemo(() => nodes.filter((n) => !n.parentId && n.nodeKind === "folder").sort(byRootLevel), [nodes]);
  const current = (pickedId && byId.get(pickedId)) || roots[0] || null;
  const dragSrc = dragId ? (byId.get(dragId) ?? null) : null;

  const expandPath = (id: string) => {
    const ids = folderPathKeys(id, byId);
    setExpandedKeys((keys) => [...new Set([...keys, ...ids])]);
  };

  // 只选中这一行（或都不选），连选起点也落在它上面。
  const selectOnly = (id: string | null) => {
    setListFocusId(id);
    setSelIds(id ? new Set([id]) : NO_SEL);
    anchorId.current = id;
  };

  const clearFile = () => {
    selectOnly(null);
    onSelectFile(null);
  };

  const pickFolder = (id: string) => {
    setPickedId(id);
    clearFile();
    expandPath(id);
  };

  const pickFile = (n: FSNode) => {
    if (n.parentId) {
      setPickedId(n.parentId);
      expandPath(n.parentId);
    }
    onSelectFile(n);
  };

  useEffect(() => {
    if (expandInited.current || !roots.length) return;
    expandInited.current = true;
    setExpandedKeys([...roots.map((r) => r.id), PERSONAL_GROUP_KEY]);
  }, [roots]);

  useEffect(() => {
    if (!overId || !dragSrc) return;
    const dest = byId.get(overId);
    if (overId !== PERSONAL_GROUP_KEY && dest?.nodeKind !== "folder") return;
    const t = window.setTimeout(() => {
      const ids = overId === PERSONAL_GROUP_KEY ? [PERSONAL_GROUP_KEY] : folderPathKeys(overId, byId);
      setExpandedKeys((keys) => [...new Set([...keys, ...ids])]);
    }, 450);
    return () => window.clearTimeout(t);
  }, [overId, dragSrc, byId]);

  // 当前文件夹一变就把树滚到它：上下取最近，左右露出名字开头；等展开动画走完再量。
  const currentId = current?.id;
  useEffect(() => {
    if (!currentId) return;
    const t = window.setTimeout(() => {
      const body = treeBodyRef.current;
      const el = body?.querySelector<HTMLElement>(`[data-fs-id="${currentId}"]`);
      if (!body || !el) return;
      const b = body.getBoundingClientRect();
      const r = el.getBoundingClientRect();
      if (r.top < b.top) body.scrollTop += r.top - b.top - 8;
      else if (r.bottom > b.bottom) body.scrollTop += r.bottom - b.bottom + 8;
      if (r.left < b.left || r.right > b.right) body.scrollLeft = Math.max(0, body.scrollLeft + r.left - b.left - 48);
    }, 320);
    return () => window.clearTimeout(t);
  }, [currentId]);

  // 树只能横滚时，竖滚轮直接拿来横滚：Windows 普通鼠标没有横向滚轮。
  useEffect(() => {
    const body = treeBodyRef.current;
    if (!body) return;
    const onWheel = (e: WheelEvent) => {
      if (e.shiftKey || e.deltaX !== 0 || e.deltaY === 0) return;
      if (body.scrollHeight > body.clientHeight || body.scrollWidth <= body.clientWidth) return;
      e.preventDefault();
      body.scrollLeft += e.deltaY;
    };
    body.addEventListener("wheel", onWheel, { passive: false });
    return () => body.removeEventListener("wheel", onWheel);
  }, []);

  const crumbs = useMemo(() => {
    const parts: FSNode[] = [];
    const seen = new Set<string>();
    let cur: FSNode | undefined = current ?? undefined;
    while (cur && !seen.has(cur.id)) {
      seen.add(cur.id);
      parts.unshift(cur);
      cur = cur.parentId ? byId.get(cur.parentId) : undefined;
    }
    return parts;
  }, [current, byId]);

  const children = useMemo(() => {
    if (!current) return none;
    return nodes
      .filter((n) => n.parentId === current.id)
      .sort((a, b) => {
        if (a.nodeKind !== b.nodeKind) return a.nodeKind === "folder" ? -1 : 1;
        return fsNodeTitle(a).localeCompare(fsNodeTitle(b), "zh");
      });
  }, [nodes, current]);

  const needle = query.trim().toLowerCase();
  const searching = Boolean(needle || weldFilter !== "all" || kindFilter !== "all");
  const hits = useMemo(() => {
    if (!searching) return none;
    return nodes
      .filter((n) => matchesFSSearch(n, needle, weldFilter, kindFilter))
      .sort((a, b) => {
        if (a.nodeKind !== b.nodeKind) return a.nodeKind === "folder" ? -1 : 1;
        return fsNodeTitle(a).localeCompare(fsNodeTitle(b), "zh");
      });
  }, [nodes, searching, needle, weldFilter, kindFilter]);
  const shown = searching ? hits : children;

  const openHit = (n: FSNode) => {
    pickFile(n);
    selectOnly(n.id);
  };

  // 单击列表行和方向键选中走同一套。
  const focusRow = (n: FSNode) => {
    if (searching) {
      openHit(n);
      return;
    }
    selectOnly(n.id);
    if (n.nodeKind === "folder") {
      expandPath(n.id);
      onSelectFile(null);
    } else pickFile(n);
  };

  // 多选落定：只剩一行就照单选打开；否则只标记选中，不开详情。
  const applySel = (ids: Set<string>, leadId: string) => {
    if (ids.size === 1) {
      const only = byId.get([...ids][0]);
      if (only) {
        const keep = anchorId.current;
        focusRow(only);
        anchorId.current = keep ?? only.id;
        return;
      }
    }
    setSelIds(ids);
    setListFocusId(ids.has(leadId) ? leadId : ([...ids][0] ?? null));
    onSelectFile(null);
  };

  // Ctrl 点：把这一行加进或移出选中。
  const toggleRow = (n: FSNode) => {
    const next = new Set(selIds);
    if (next.has(n.id)) next.delete(n.id);
    else next.add(n.id);
    anchorId.current = n.id;
    applySel(next, n.id);
  };

  // Shift 点或 Shift 加方向键：从连选起点一直选到这一行。
  const rangeTo = (n: FSNode) => {
    const from = shown.findIndex((x) => x.id === (anchorId.current ?? listFocusId));
    const to = shown.findIndex((x) => x.id === n.id);
    if (from < 0 || to < 0) {
      focusRow(n);
      return;
    }
    const [a, b] = from <= to ? [from, to] : [to, from];
    applySel(new Set(shown.slice(a, b + 1).map((x) => x.id)), n.id);
  };

  const selectAll = () => {
    if (!shown.length) return;
    applySel(new Set(shown.map((x) => x.id)), listFocusId && selIds.has(listFocusId) ? listFocusId : shown[0].id);
  };

  // 换目录、换搜索后列表重排，选中行在列表里就滚到可见处。
  useEffect(() => {
    if (!listFocusId || !shown.some((n) => n.id === listFocusId)) return;
    const el = document.querySelector(`.fs-list-body [data-fs-id="${listFocusId}"]`);
    el?.scrollIntoView({ block: "nearest" });
  }, [listFocusId, shown]);

  // 选中行已不在当前列表（被删、被搬走、搜索换了）就在渲染时清掉选中，记一次丢失；提交后再告诉上层清详情。
  const [lostFocus, setLostFocus] = useState(0);
  if (listFocusId && !shown.some((n) => n.id === listFocusId)) {
    setListFocusId(null);
    setLostFocus((k) => k + 1);
  }
  const clearDetail = useEffectEvent(() => onSelectFile(null));
  useEffect(() => {
    if (lostFocus) clearDetail();
  }, [lostFocus]);

  // 选中的行只认当前列表里还在的；被删、被搬走或换了目录的在渲染时清掉。
  const picked = useMemo(() => shown.filter((n) => selIds.has(n.id)), [shown, selIds]);
  if (selIds.size !== picked.length) setSelIds(new Set(picked.map((n) => n.id)));
  const multi = picked.length > 1;
  const fileCounts = useMemo(() => innerFileCounts(nodes), [nodes]);

  const onErr = (err: unknown) => message.error(errorMessage(err));
  const allowFile = (n: FSNode) => Boolean((canCreateFile ?? writable)(n));

  const askName = (title: string, initial: string, onOk: (name: string) => void) => {
    let value = initial;
    modal.confirm({
      title,
      content: <Input defaultValue={initial} autoFocus onChange={(e) => (value = e.target.value)} />,
      onOk: () => {
        const name = value.trim();
        if (!name) {
          message.error("请输入名称");
          return Promise.reject();
        }
        onOk(name);
      },
    });
  };

  const newFolder = (parent: FSNode) => {
    askName("新建文件夹", "新建文件夹", (name) => {
      mkdir.mutate({ parentId: parent.id, name }, { onError: onErr, onSuccess: () => message.success("已创建") });
    });
  };

  const renameFolder = (n: FSNode) => {
    askName("重命名", n.name, (name) => {
      rename.mutate({ id: n.id, name }, { onError: onErr, onSuccess: () => message.success("已改名") });
    });
  };

  const deleteNode = (n: FSNode) => {
    modal.confirm({
      title: `删除「${fsNodeTitle(n)}」？`,
      content: n.nodeKind === "folder" ? `文件夹里的${noun}也会删掉。` : noun === "工艺" ? "删除后不能恢复。若已被工程依赖会拒绝。" : "删除后不能恢复。",
      okButtonProps: { danger: true },
      onOk: () =>
        // 删文件带上页面看到的修订，别人刚改过就回修订冲突，不删掉新版（D-44）。
        remove.mutate(n.nodeKind === "file" && n.asset ? { id: n.id, expected: n.asset.revision } : n.id, {
          onError: onErr,
          onSuccess: () => {
            message.success("已删除");
            if (n.id === pickedId && n.parentId) setPickedId(n.parentId);
            if (n.id === listFocusId || n.nodeKind === "file") clearFile();
          },
        }),
    });
  };

  // 批量删除被拒：有文件仍被工程依赖就点名是谁占着；其余错误照常提示。
  const showDeleteError = (err: unknown) => {
    const blocked = fsBlockedOf(err);
    if (!blocked) {
      onErr(err);
      return;
    }
    modal.error({
      title: `有 ${blocked.total} 个${noun}仍被工程依赖，一个都没删`,
      width: 560,
      content: (
        <div className="fs-blockers">
          {blocked.blockers.map((b) => (
            <div key={`${b.code}/${b.name}`}>
              「{b.name}」被 {b.usedBy.map((u) => `「${u}」`).join("、")}
              {b.usedBy.length >= 5 ? " 等工程" : ""} 依赖
            </div>
          ))}
          {blocked.total > blocked.blockers.length ? <div>…… 共 {blocked.total} 个，这里只列出前 {blocked.blockers.length} 个</div> : null}
          <div className="fs-blockers-tip">先删掉这些工程，或去掉这几项再删。</div>
        </div>
      ),
    });
  };

  // 删除选中的多项：没权限删的跳过并在确认框里说明；整批预检，有一个删不了就一个都不删。
  const deleteMany = (list: FSNode[]) => {
    const ok = list.filter((n) => n.parentId && writable(n));
    const skipped = list.length - ok.length;
    if (!ok.length) {
      message.warning("选中的都不能删：只读内容或没有权限");
      return;
    }
    if (ok.length > FS_BATCH_MAX) {
      message.warning(`一次最多删 ${FS_BATCH_MAX} 项，请分批删`);
      return;
    }
    const folders = ok.filter((n) => n.nodeKind === "folder");
    const files = ok.length - folders.length + folders.reduce((sum, f) => sum + (fileCounts.get(f.id) ?? 0), 0);
    modal.confirm({
      title: `删除选中的 ${ok.length} 项？`,
      content: (
        <div>
          <div>{folders.length ? `共 ${folders.length} 个文件夹、${files} 个${noun}（含文件夹里的）` : `共 ${files} 个${noun}`}，删除后不能恢复。</div>
          {noun === "工艺" ? <div>有工艺仍被工程依赖时，整批都不删。</div> : null}
          {skipped ? <div>另有 {skipped} 项不能删（只读或没有权限），会跳过。</div> : null}
        </div>
      ),
      okText: "删除",
      okButtonProps: { danger: true },
      onOk: () =>
        removeMany.mutate(ok.map((n) => (n.nodeKind === "file" && n.asset ? { nodeId: n.id, expected: n.asset.revision } : { nodeId: n.id })), {
          onError: showDeleteError,
          onSuccess: () => {
            message.success(`已删除 ${ok.length} 项`);
            clearFile();
          },
        }),
    });
  };

  const copyNode = (n: FSNode) => {
    if (!canCopyNode(n)) return;
    setClipId(n.id);
    message.success("已复制");
  };

  const pasteInto = (dest: FSNode) => {
    const clip = clipId ? byId.get(clipId) : undefined;
    // 副本建在本人名下，别人的个人树不能贴，和新建同一口径。
    if (!clip || !writable(dest) || !allowFile(dest) || !canCopyInto(clip, dest, byId)) return;
    copy.mutate(
      { id: clip.id, parentId: dest.id },
      {
        onError: onErr,
        onSuccess: () => {
          message.success("已粘贴");
          expandPath(dest.id);
        },
      },
    );
  };

  const pasteItem = (dest: FSNode | null) => {
    const clip = clipId ? byId.get(clipId) : undefined;
    const ok = Boolean(dest && writable(dest) && allowFile(dest) && clip && canCopyInto(clip, dest, byId));
    return {
      key: "paste",
      label: "粘贴",
      disabled: !ok,
      onClick: () => {
        if (dest) pasteInto(dest);
      },
    };
  };

  const moveTo = (n: FSNode) => {
    const folders = nodes.filter((x) => x.nodeKind === "folder" && canMoveInto(n, x, byId, writable));
    let target = folders.find((f) => !f.parentId)?.id ?? folders[0]?.id ?? "";
    modal.confirm({
      title: `移动「${fsNodeTitle(n)}」`,
      content: (
        <select defaultValue={target} style={{ width: "100%" }} onChange={(e) => (target = e.target.value)}>
          {folders.map((f) => (
            <option key={f.id} value={f.id}>
              {fsFolderPath(f, byId)}
            </option>
          ))}
        </select>
      ),
      onOk: () => {
        if (!target) return Promise.reject();
        move.mutate({ id: n.id, parentId: target }, { onError: onErr, onSuccess: () => message.success("已移动") });
      },
    });
  };

  const endDrag = () => {
    setDragId(null);
    setOverId(null);
    window.setTimeout(() => {
      didDrag.current = false;
    }, 50);
  };

  const beginDrag = (n: FSNode, e: DragEvent) => {
    if (!n.parentId || !writable(n)) {
      e.preventDefault();
      return;
    }
    e.stopPropagation();
    e.dataTransfer.setData("text/plain", n.id);
    e.dataTransfer.effectAllowed = "move";
    didDrag.current = true;
    setDragId(n.id);
  };

  const hoverDest = (dest: FSNode, e: DragEvent) => {
    e.preventDefault();
    e.stopPropagation();
    if (dragSrc && canMoveInto(dragSrc, dest, byId, writable)) {
      e.dataTransfer.dropEffect = "move";
      setOverId(dest.id);
      return;
    }
    e.dataTransfer.dropEffect = "none";
    setOverId(null);
  };

  // 分组不收文件，只在拖个人树内容悬停时展开，好把目标目录露出来。
  const hoverGroup = (e: DragEvent) => {
    e.preventDefault();
    e.stopPropagation();
    e.dataTransfer.dropEffect = "none";
    setOverId(dragSrc?.treeLevel === "personal" ? PERSONAL_GROUP_KEY : null);
  };

  const dropInto = (dest: FSNode, e: DragEvent) => {
    e.preventDefault();
    e.stopPropagation();
    const src = dragSrc ?? byId.get(e.dataTransfer.getData("text/plain"));
    endDrag();
    if (!src || !canMoveInto(src, dest, byId, writable)) return;
    move.mutate(
      { id: src.id, parentId: dest.id },
      {
        onError: onErr,
        onSuccess: () => {
          message.success("已移动");
          expandPath(dest.id);
          if (src.id === listFocusId) clearFile();
        },
      },
    );
  };

  // 工艺页和工程页都能复制粘贴；工程连带复制普通工艺。
  const clipOk = kind === "process" || kind === "project";

  const folderMenu = (n: FSNode): MenuProps["items"] => {
    const write = writable(n);
    const makeFile = allowFile(n);
    return [
      write ? { key: "new-folder", label: "新建文件夹", onClick: () => newFolder(n) } : null,
      makeFile ? { key: "new-file", label: `新建${noun}`, onClick: () => onNewProcess(n) } : null,
      clipOk ? { type: "divider" } : null,
      clipOk && n.parentId ? { key: "copy", label: "复制", disabled: !canCopyNode(n), onClick: () => copyNode(n) } : null,
      clipOk ? pasteItem(n) : null,
      write && n.parentId ? { type: "divider" } : null,
      write && n.parentId ? { key: "rename", label: "重命名", onClick: () => renameFolder(n) } : null,
      write && n.parentId ? { key: "move", label: "移动到…", onClick: () => moveTo(n) } : null,
      write && n.parentId ? { key: "delete", label: "删除", danger: true, onClick: () => deleteNode(n) } : null,
    ].filter(Boolean) as MenuProps["items"];
  };

  const fileMenu = (n: FSNode): MenuProps["items"] => {
    const write = writable(n);
    return [
      { key: "open", label: "打开", onClick: () => pickFile(n) },
      clipOk ? { type: "divider" } : null,
      clipOk ? { key: "copy", label: "复制", disabled: !canCopyNode(n), onClick: () => copyNode(n) } : null,
      clipOk ? pasteItem(current) : null,
      write ? { type: "divider" } : null,
      write ? { key: "move", label: "移动到…", onClick: () => moveTo(n) } : null,
      write ? { key: "delete", label: "删除", danger: true, onClick: () => deleteNode(n) } : null,
    ].filter(Boolean) as MenuProps["items"];
  };

  const menuOf = (n: FSNode | null) => {
    if (!n) return [];
    return n.nodeKind === "file" ? fileMenu(n) : folderMenu(n);
  };

  // 多选时的右键菜单：这一步只有删除，移动和复制仍是单个的操作。
  const multiMenu = (): MenuProps["items"] => [
    {
      key: "delete-many",
      label: `删除选中的 ${picked.length} 项`,
      danger: true,
      disabled: !picked.some((n) => n.parentId && writable(n)),
      onClick: () => deleteMany(picked),
    },
  ];

  const openListMenu = (e: MouseEvent) => {
    const hit = (e.target as HTMLElement).closest("[data-fs-id]");
    const hitId = hit?.getAttribute("data-fs-id") ?? null;
    // 在选中的多行上右键，菜单对这一批生效；在别的行上右键就改成只选那一行。
    if (multi && hitId && selIds.has(hitId)) {
      flushSync(() => setListMenu(multiMenu()));
      return;
    }
    const id = hitId ?? current?.id ?? null;
    flushSync(() => {
      if (multi && hitId) {
        selectOnly(hitId);
        onSelectFile(null);
      }
      setListMenu(menuOf(id ? (byId.get(id) ?? null) : current));
    });
  };

  const openTreeMenu = (e: MouseEvent) => {
    const row = (e.target as HTMLElement).closest(".ant-tree-treenode");
    const hit = (row as HTMLElement | null)?.querySelector("[data-fs-id]") ?? (e.target as HTMLElement).closest("[data-fs-id]");
    const id = hit?.getAttribute("data-fs-id");
    const n = id ? byId.get(id) : null;
    flushSync(() => {
      if (n?.nodeKind === "folder") setPickedId(n.id);
      setTreeMenu(n?.nodeKind === "folder" ? folderMenu(n) : []);
    });
  };

  const onExplorerKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if ((e.target as HTMLElement).closest("input, textarea, .fs-detail")) return;
    const focus = (listFocusId && byId.get(listFocusId)) || null;
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "a") {
      e.preventDefault();
      selectAll();
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "c") {
      if (!multi && focus && canCopyNode(focus)) {
        e.preventDefault();
        copyNode(focus);
      }
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "v") {
      if (current) {
        e.preventDefault();
        pasteInto(current);
      }
      return;
    }
    // 方向键在文件列表里移动选中，和资源管理器一样；树自己有方向键，不抢。
    const step = { ArrowUp: -1, ArrowDown: 1, Home: -Infinity, End: Infinity }[e.key];
    if (step !== undefined && !e.altKey && !e.ctrlKey && !e.metaKey && !(e.target as HTMLElement).closest(".fs-tree")) {
      if (!shown.length) return;
      e.preventDefault();
      const at = focus ? shown.findIndex((n) => n.id === focus.id) : -1;
      const next = at < 0 ? (step < 0 ? shown.length - 1 : 0) : Math.min(shown.length - 1, Math.max(0, at + step));
      // 按住 Shift 走方向键是连选，和资源管理器一样。
      if (e.shiftKey) rangeTo(shown[next]);
      else focusRow(shown[next]);
      return;
    }
    if (((e.key === "Backspace" && !e.altKey) || (e.altKey && e.key === "ArrowUp")) && current?.parentId) {
      e.preventDefault();
      pickFolder(current.parentId);
      return;
    }
    if (e.key === "Enter" && focus && !multi) {
      e.preventDefault();
      if (searching) openHit(focus);
      else if (focus.nodeKind === "folder") pickFolder(focus.id);
      else pickFile(focus);
      return;
    }
    if (e.key === "F2" && !multi && focus?.nodeKind === "folder" && focus.parentId && writable(focus)) {
      e.preventDefault();
      renameFolder(focus);
      return;
    }
    if (e.key === "Delete" && multi) {
      e.preventDefault();
      deleteMany(picked);
      return;
    }
    if (e.key === "Delete" && focus?.parentId && writable(focus)) {
      e.preventDefault();
      deleteNode(focus);
    }
  };

  const treeData = (() => {
    const walk = (id: string): TreeDataNode => {
      const n = byId.get(id);
      const folders = nodes.filter((x) => x.parentId === id && x.nodeKind === "folder");
      return {
        key: id,
        title: n ? (
          <TreeTitle
            n={n}
            label={isPersonalRoot(n) ? fsPersonalRootName(n) : undefined}
            count={folderCounts.get(n.id) ?? 0}
            dragging={dragId === n.id}
            over={overId === n.id}
            canDrag={Boolean(n.parentId && writable(n))}
            onDragStart={(e) => beginDrag(n, e)}
            onDragOver={(e) => hoverDest(n, e)}
            onDrop={(e) => dropInto(n, e)}
          />
        ) : (
          id
        ),
        children: folders.map((f) => walk(f.id)),
      };
    };
    const top = roots.filter((r) => !isPersonalRoot(r)).map((r) => walk(r.id));
    const personal = roots.filter(isPersonalRoot).sort(byPersonalRootName);
    if (personal.length) {
      top.push({
        key: PERSONAL_GROUP_KEY,
        title: (
          <span className="fs-tree-title" onDragOver={hoverGroup}>
            <FolderOutlined />
            <span className="fs-tree-name">个人级</span>
            <span className="fs-tree-count">{personal.reduce((sum, r) => sum + (folderCounts.get(r.id) ?? 0), 0)}</span>
          </span>
        ),
        children: personal.map((r) => walk(r.id)),
      });
    }
    return top;
  })();

  const listDropClass = current && overId === current.id && !children.some((n) => n.id === overId && n.nodeKind === "folder") ? " is-drop" : "";

  // 拖树栏右边线调宽；松手才落盘。
  const startResize = (e: PointerEvent<HTMLDivElement>) => {
    const col = treeColRef.current;
    if (!col || e.button !== 0) return;
    e.preventDefault();
    const startX = e.clientX;
    const startW = col.getBoundingClientRect().width;
    // 右边两栏至少留 400px，窄屏上拖不掉文件列表和详情。
    const max = Math.max(TREE_W_MIN, Math.min(TREE_W_MAX, (col.parentElement?.clientWidth ?? 0) - 400));
    let w = startW;
    setResizing(true);
    const onMove = (ev: globalThis.PointerEvent) => {
      w = Math.round(Math.min(max, Math.max(TREE_W_MIN, startW + ev.clientX - startX)));
      setTreeW(w);
    };
    const onUp = () => {
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", onUp);
      setResizing(false);
      saveTreeWidth(w);
    };
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onUp);
  };

  const explorerStyle = treeW ? ({ "--fs-tree-w": `${treeW}px` } as CSSProperties) : undefined;

  return (
    <div className="fs-explorer" style={explorerStyle} tabIndex={0} onKeyDown={onExplorerKey} onDragEnd={endDrag}>
      <Dropdown menu={{ items: treeMenu }} trigger={["contextMenu"]}>
        <div ref={treeColRef} className="fs-col fs-tree" onContextMenu={openTreeMenu}>
          <div className="fs-col-head">
            <Typography.Text strong>文件树</Typography.Text>
          </div>
          <div className="fs-tree-body" ref={treeBodyRef}>
            {q.isLoading ? (
              <Typography.Text type="secondary">载入目录…</Typography.Text>
            ) : failed ? (
              <Space direction="vertical" size={8}>
                <Typography.Text type="danger">{errorMessage(q.error)}</Typography.Text>
                <Button size="small" loading={q.isFetching} onClick={() => void q.refetch()}>
                  重试
                </Button>
              </Space>
            ) : (
              <Tree
                blockNode
                selectedKeys={current ? [current.id] : []}
                expandedKeys={expandedKeys}
                treeData={treeData}
                onExpand={(keys) => setExpandedKeys(keys.map(String))}
                onSelect={(_, info) => {
                  const id = String(info.node.key);
                  if (id === PERSONAL_GROUP_KEY) {
                    setExpandedKeys((keys) => (keys.includes(id) ? keys : [...keys, id]));
                    return;
                  }
                  const n = byId.get(id);
                  if (n?.nodeKind !== "folder") return;
                  setPickedId(id);
                  clearFile();
                  // 点名字只展开不收起，看已展开文件夹的内容不会把下级收掉；收起点箭头。
                  setExpandedKeys((keys) => (keys.includes(id) ? keys : [...keys, id]));
                }}
              />
            )}
          </div>
          <div
            className={`fs-tree-resize${resizing ? " is-active" : ""}`}
            title="拖动调整宽度，双击恢复默认"
            onPointerDown={startResize}
            onDoubleClick={() => {
              setTreeW(null);
              saveTreeWidth(null);
            }}
          />
        </div>
      </Dropdown>
      <div className="fs-col fs-list">
        <div className="fs-col-head">
          <Typography.Text strong>文件列表</Typography.Text>
          {multi ? (
            <Typography.Text type="secondary" style={{ marginLeft: 8 }}>
              已选 {picked.length} 项
            </Typography.Text>
          ) : null}
          {searching ? (
            <div className="fs-crumbs">
              <span className="fs-crumb-sep">搜索结果 {hits.length} 项</span>
            </div>
          ) : crumbs.length > 0 ? (
            <div className="fs-crumbs">
              {crumbs.map((c, i) => (
                <span key={c.id} className="fs-crumb-wrap">
                  {i > 0 ? <span className="fs-crumb-sep">/</span> : null}
                  <button
                    type="button"
                    className={`fs-crumb${overId === c.id ? " is-drop" : ""}`}
                    onClick={() => pickFolder(c.id)}
                    onDragOver={(e) => hoverDest(c, e)}
                    onDrop={(e) => dropInto(c, e)}
                  >
                    {fsNodeTitle(c)}
                  </button>
                </span>
              ))}
            </div>
          ) : null}
        </div>
        <Dropdown menu={{ items: listMenu }} trigger={["contextMenu"]}>
          <div
            className={`fs-list-body${searching ? "" : listDropClass}`}
            onContextMenu={openListMenu}
            onClick={(e) => {
              if ((e.target as HTMLElement).closest(".fs-row")) return;
              clearFile();
            }}
            onDragOver={(e) => {
              if (!searching && current) hoverDest(current, e);
            }}
            onDrop={(e) => {
              if (!searching && current) dropInto(current, e);
            }}
          >
            {failed ? (
              <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description="目录没拉到" />
            ) : shown.length === 0 ? (
              <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={searching ? `没有符合的${noun}` : "这个文件夹是空的"} />
            ) : (
              shown.map((n) => (
                <button
                  key={n.id}
                  type="button"
                  data-fs-id={n.id}
                  draggable={Boolean(!multi && !searching && n.parentId && writable(n))}
                  aria-selected={selIds.has(n.id)}
                  className={`fs-row${(multi ? selIds.has(n.id) : n.id === listFocusId || (n.assetId && n.assetId === selectedAssetId)) ? " is-on" : ""}${multi && selIds.has(n.id) ? " is-multi" : ""}${overId === n.id && n.nodeKind === "folder" ? " is-drop" : ""}${dragId === n.id ? " is-drag" : ""}${!multi && !searching && n.parentId && writable(n) ? " is-grab" : ""}`}
                  onDragStart={(e) => beginDrag(n, e)}
                  onDragOver={(e) => {
                    if (!searching && n.nodeKind === "folder") hoverDest(n, e);
                  }}
                  onDrop={(e) => {
                    if (!searching && n.nodeKind === "folder") dropInto(n, e);
                  }}
                  onClick={(e) => {
                    if (didDrag.current) return;
                    if (e.shiftKey) rangeTo(n);
                    else if (e.ctrlKey || e.metaKey) toggleRow(n);
                    else focusRow(n);
                  }}
                  onDoubleClick={() => {
                    if (didDrag.current) return;
                    if (searching) {
                      openHit(n);
                      return;
                    }
                    if (n.nodeKind === "folder") pickFolder(n.id);
                    else pickFile(n);
                  }}
                >
                  {n.nodeKind === "folder" ? <FolderOutlined /> : <FileOutlined />}
                  <span className="fs-row-main">
                    {listRow(n)}
                    {searching ? (
                      <Typography.Text type="secondary" className="fs-hit-path">
                        {n.parentId ? fsFolderPath(byId.get(n.parentId) ?? n, byId) : fsFolderPath(n, byId)}
                      </Typography.Text>
                    ) : null}
                  </span>
                </button>
              ))
            )}
          </div>
        </Dropdown>
      </div>
      <div className="fs-col fs-detail">
        <div className="fs-col-head">
          <Typography.Text strong>文件详情</Typography.Text>
        </div>
        <div className="fs-detail-body">
          {multi ? <Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={`已选 ${picked.length} 项，按 Delete 或右键删除`} /> : null}
          {/* 多选时只是藏起详情，不卸载，没保存的编辑内容还在。 */}
          <div style={multi ? { display: "none" } : { display: "contents" }}>{detail}</div>
        </div>
      </div>
    </div>
  );
}
