import { HolderOutlined } from "@ant-design/icons";
import { Button, Input, InputNumber, Popconfirm, Select, Space, Switch, Typography } from "antd";
import { useRef, useState, type DragEvent } from "react";
import { defaultItemFromFields, enumOptions, isNumField, kindOf, type ContentSchema, type TemplateField } from "@/features/templates/schema";
import {
  ITEM_MULTI,
  ITEM_SINGLE,
  ITEM_TBAR,
  SEED_TPL_MULTI,
  SEED_TPL_SINGLE,
  SEED_TPL_TBAR,
  TEACH_FOUR_POINT,
  TEACH_LASER,
  WELD_MULTI,
  WELD_SINGLE,
  WELD_TBAR,
  itemFields,
  weldKindLabel,
} from "@/features/templates/projectKinds";
import { newId } from "@/shared/id";
import { ProcessTreeSelect, type ProcessOption } from "./ProcessTreeSelect";

export type { ProcessOption };
export type ProjectTpl = { id: string; name?: string; schema?: ContentSchema };

type Weld = Record<string, unknown>;

function asObj(v: unknown): Weld {
  if (v && typeof v === "object" && !Array.isArray(v)) return v as Weld;
  return {};
}

function asArr(v: unknown): unknown[] {
  return Array.isArray(v) ? v : [];
}

function str(v: unknown) {
  return typeof v === "string" ? v : v == null ? "" : String(v);
}

function num(v: unknown) {
  if (typeof v === "number" && Number.isFinite(v)) return v;
  const n = Number(v);
  return Number.isFinite(n) ? n : 0;
}

// capIds 按示教器口径取盖面：盖面组非空就只用组里非空的那些，组是空的才用旧字段。
function capIds(row: Weld): string[] {
  const raw = asArr(row.capProcessIds);
  if (raw.length) return raw.map((v) => str(v).trim()).filter(Boolean);
  const one = str(row.capProcessId).trim();
  return one ? [one] : [];
}

// withFirstCap 改第一道盖面：有盖面组时组里第一项一起改，清空就删掉这一道；旧字段跟着第一道。
function withFirstCap(row: Weld, id: string): Weld {
  if (!asArr(row.capProcessIds).length) return { ...row, capProcessId: id };
  const ids = capIds(row);
  if (id) ids[0] = id;
  else ids.splice(0, 1);
  return { ...row, capProcessIds: ids, capProcessId: ids[0] ?? "" };
}

function isOn(v: unknown) {
  return v === true || v === "是" || v === "true";
}

function emptyPoint(type: string) {
  return {
    id: newId(),
    type,
    pose: null as Weld | null,
    jointAngles: null as number[] | null,
  };
}

const POINT_NAMES: Record<string, string> = {
  START_SAFE: "起安",
  START: "起点",
  MIDDLE: "中间",
  ARC_MIDDLE: "圆中",
  END: "终点",
  END_SAFE: "终安",
  GROOVE_A_LOWER: "A下",
  GROOVE_B_LOWER: "B下",
  GROOVE_A_UPPER: "A上",
  GROOVE_B_UPPER: "B上",
  // 激光示教的下面板两点，叫法与示教器一致（D-98）
  LASER_BASE_1: "底1",
  LASER_BASE_2: "底2",
};

const POINT_COLORS: Record<string, string> = {
  START_SAFE: "#9e9e9e",
  END_SAFE: "#9e9e9e",
  START: "#f44336",
  END: "#f44336",
  MIDDLE: "#2196f3",
  ARC_MIDDLE: "#ff9800",
  GROOVE_A_LOWER: "#00897b",
  GROOVE_B_LOWER: "#00897b",
  GROOVE_A_UPPER: "#00897b",
  GROOVE_B_UPPER: "#00897b",
  LASER_BASE_1: "#6a1b9a",
  LASER_BASE_2: "#6a1b9a",
};

const LASER_BASE = new Set(["LASER_BASE_1", "LASER_BASE_2"]);

// tbarPoints 照示教器 TBarWeldViewModel.addWeldPath 建 T 排焊道占位点：底1/底2 一开始就带上，四点示教时界面不列（D-69、D-98）。
function tbarPoints() {
  return [
    emptyPoint("START_SAFE"),
    emptyPoint("GROOVE_A_LOWER"),
    emptyPoint("GROOVE_B_LOWER"),
    emptyPoint("GROOVE_A_UPPER"),
    emptyPoint("GROOVE_B_UPPER"),
    emptyPoint("LASER_BASE_1"),
    emptyPoint("LASER_BASE_2"),
    emptyPoint("START"),
    emptyPoint("END"),
    emptyPoint("END_SAFE"),
  ];
}

function isLaserTeach(weld: Weld) {
  return str(weld.teachMode) === TEACH_LASER;
}

// tbarPointShown 四点示教不列底1、底2，激光示教全列；与示教器 isTBarCollectable(teachMode) 同口径。
function tbarPointShown(weld: Weld, type: string) {
  return isLaserTeach(weld) || !LASER_BASE.has(type);
}

// withLaserBase 切到激光示教时补齐底1、底2（老焊道可能没有），位置同示教器 ensureLaserBasePoints：插在终安前，底2 紧跟底1。
function withLaserBase(weld: Weld): Weld {
  if (!isLaserTeach(weld)) return weld;
  const points = asArr(weld.points).map(asObj);
  let selected = num(weld.selectedPointIndex);
  let changed = false;
  for (const type of ["LASER_BASE_1", "LASER_BASE_2"]) {
    if (points.some((p) => str(p.type) === type)) continue;
    const endSafe = points.findIndex((p) => str(p.type) === "END_SAFE");
    const base1 = points.findIndex((p) => str(p.type) === "LASER_BASE_1");
    const at = type === "LASER_BASE_2" && base1 >= 0 ? base1 + 1 : endSafe >= 0 ? endSafe : points.length;
    points.splice(at, 0, emptyPoint(type));
    if (selected >= at) selected += 1;
    changed = true;
  }
  return changed ? { ...weld, points, selectedPointIndex: selected } : weld;
}

const POSE_FIELDS: { key: string; label: string }[] = [
  { key: "x", label: "X" },
  { key: "y", label: "Y" },
  { key: "z", label: "Z" },
  { key: "rx", label: "Rx" },
  { key: "ry", label: "Ry" },
  { key: "rz", label: "Rz" },
  { key: "ext1", label: "外轴" },
];

// poseMissing 位姿还没填的分量；外轴可以不填，缺省 0。
function poseMissing(pose: Weld) {
  return POSE_FIELDS.filter((f) => f.key !== "ext1" && pose[f.key] == null).map((f) => f.label);
}

function samePose(a: Weld, b: Weld) {
  return POSE_FIELDS.every((f) => (a[f.key] == null) === (b[f.key] == null) && num(a[f.key]) === num(b[f.key]));
}

// usePoseEdit 手填坐标。位姿和关节成对：坐标变了，示教时的关节和拍摄位（stale）一并作废，否则示教器照旧关节走回原位置。
// 改之前的点先留一份，逐字敲回原坐标时整份还原，不因中途经过别的数就丢了关节。没填的分量空着，不补 0 冒充已采集。
function usePoseEdit() {
  const kept = useRef(new Map<string, Weld>());
  return {
    // 坐标没变（清空输入框、同值）给 null，不用回写。
    edit: (id: string, pt: Weld, key: string, v: number | null, stale: Weld): Weld | null => {
      const pose = asObj(pt.pose);
      if (v == null || (pose[key] != null && num(pose[key]) === v)) return null;
      const origin = kept.current.get(id) ?? pt;
      kept.current.set(id, origin);
      const next = { ext1: 0, ...pose, [key]: v };
      return samePose(asObj(origin.pose), next) ? origin : { ...pt, pose: next, ...stale };
    },
    forget: (id: string) => kept.current.delete(id),
  };
}

function pointName(type: string) {
  return POINT_NAMES[type] || type;
}

function hasPose(pt: Weld) {
  return poseMissing(asObj(pt.pose)).length === 0;
}

function pointHost(kind: string, weld: Weld) {
  return kind === WELD_MULTI ? asObj(weld.basePath) : weld;
}

function readPoints(kind: string, weld: Weld) {
  return asArr(pointHost(kind, weld).points).map(asObj);
}

function writePoints(kind: string, weld: Weld, points: Weld[], selected: number) {
  if (kind === WELD_MULTI) {
    return { ...weld, basePath: { ...asObj(weld.basePath), points, selectedPointIndex: selected } };
  }
  return { ...weld, points, selectedPointIndex: selected };
}

function seedId(weldKind: string) {
  if (weldKind === WELD_MULTI) return SEED_TPL_MULTI;
  if (weldKind === WELD_TBAR) return SEED_TPL_TBAR;
  return SEED_TPL_SINGLE;
}

function seedKind(weldKind: string) {
  if (weldKind === WELD_MULTI) return ITEM_MULTI;
  if (weldKind === WELD_TBAR) return ITEM_TBAR;
  return ITEM_SINGLE;
}

// tplFields 固定取本作业类型的种子模版字段；没收到种子就用内置字段，自定义模版不参与。
function tplFields(weldKind: string, templates: ProjectTpl[]): TemplateField[] {
  const tpl = templates.find((t) => t.id === seedId(weldKind));
  return tpl?.schema?.fields ?? itemFields(seedKind(weldKind), weldKind === WELD_SINGLE);
}

// 编辑器自己有专门控件的键（身份、点列、工艺槽、间隙带等），参数区不再重复出。
const OWN_KEYS = new Set([
  "id",
  "name",
  "kind",
  "templateId",
  "points",
  "processId",
  "selectedPointIndex",
  "isEnabled",
  "gapBands",
  "extraProcesses",
  "cornerGroupParams",
  "basePath",
  "passes",
  "isBaseCompleted",
]);

const OPTION_NAMES: Record<string, string> = {
  [TEACH_FOUR_POINT]: "四点示教",
  [TEACH_LASER]: "激光示教",
};

// paramFields 按内容模版取焊道上的标量参数（T 排示教方式、板厚、坡口角、延伸、焊长、顶宽，单层延伸长度等）；字段名与示教器正文一致。
export function paramFields(weldKind: string, templates: ProjectTpl[]): TemplateField[] {
  const fields = tplFields(weldKind, templates).filter((f) => {
    if (OWN_KEYS.has(f.key) || f.key.startsWith("refPoint")) return false;
    const k = kindOf(f);
    return k === "string" || k === "enum";
  });
  // 枚举（如示教方式）放前面，决定后面哪些参数有用。
  return [...fields.filter((f) => kindOf(f) === "enum"), ...fields.filter((f) => kindOf(f) !== "enum")];
}

// emptyWeld 按 App 新建焊道：名称 + 占位点，工艺空着；固定挂本作业类型的种子模版。
export function emptyWeld(weldKind: string, templates: ProjectTpl[], index: number, arc = false): Weld {
  const item = defaultItemFromFields(tplFields(weldKind, templates), seedId(weldKind));
  item.id = newId();
  if (weldKind === WELD_MULTI) {
    item.name = `${arc ? "多层圆弧" : "多层直线"} ${index + 1}`;
    const base = asObj(item.basePath);
    const pts = [emptyPoint("START_SAFE"), emptyPoint("START")];
    if (arc) pts.push(emptyPoint("ARC_MIDDLE"));
    pts.push(emptyPoint("END"), emptyPoint("END_SAFE"));
    base.id = newId();
    base.name = "Base Path";
    base.points = pts;
    base.processId = "";
    base.isEnabled = true;
    item.basePath = base;
    item.passes = [];
    item.kind = ITEM_MULTI;
    item.isEnabled = true;
    item.isBaseCompleted = false;
    item.refPointX1 = null;
    item.refPointZ1 = null;
    item.refPointXMiddle = null;
    item.refPointZMiddle = null;
    item.refPointXEnd = null;
    item.refPointZEnd = null;
    delete item.points;
    delete item.processId;
    delete item.extraProcesses;
    delete item.selectedPointIndex;
  } else if (weldKind === WELD_TBAR) {
    item.name = `焊道 ${index + 1}`;
    item.kind = ITEM_TBAR;
    item.isEnabled = true;
    item.points = tbarPoints();
    item.processId = "";
  } else {
    item.name = `焊道 ${index + 1}`;
    item.points = [emptyPoint("START_SAFE"), emptyPoint("START"), emptyPoint("END"), emptyPoint("END_SAFE")];
    item.processId = "";
    item.kind = ITEM_SINGLE;
    item.isEnabled = true;
    item.extraProcesses = asArr(item.extraProcesses);
  }
  return item;
}

export function parseWelds(raw: string | undefined): Weld[] {
  try {
    const v = JSON.parse(raw || "[]");
    return Array.isArray(v) ? v.map(asObj) : [];
  } catch {
    return [];
  }
}

// slotOptions 照示教器：包角几何只在示教器本机选，工程里所有工艺槽（含包角组）都只给焊接参数，别的种类服务端一律不收；已挂上的留着但不能再选，标出来好改。
function slotOptions(options: ProcessOption[] | undefined, value: string): ProcessOption[] {
  const all = options ?? [];
  const out = all.filter((o) => !o.corner && !o.notWeld);
  const wrong = value ? all.find((o) => o.value === value && (o.corner || o.notWeld)) : undefined;
  if (wrong) out.push({ ...wrong, disabled: true, label: `${wrong.label} · ${wrong.corner ? "包角工艺" : "不是焊接参数"}，请改选` });
  return out;
}

// processSelect 选一个工艺槽，只给焊接工艺。
function processSelect(value: string, options: ProcessOption[] | undefined, disabled: boolean | undefined, onPick: (id: string) => void) {
  return <ProcessTreeSelect value={value} options={slotOptions(options, value)} disabled={disabled} onPick={onPick} />;
}

// withWeldProcess 改焊道工艺；带包角组的照示教器把同组焊道和组上 processId 一起改，两处始终是同一条底工艺。
function withWeldProcess(welds: Weld[], i: number, id: string): Weld[] {
  const own = welds[i];
  if (!isObj(own.cornerGroupParams)) return welds.map((w, j) => (j === i ? { ...w, processId: id } : w));
  const group = str(asObj(own.cornerGroupParams).groupId);
  return welds.map((w, j) => {
    const cg = asObj(w.cornerGroupParams);
    const hit = j === i || (group !== "" && isObj(w.cornerGroupParams) && str(cg.groupId) === group);
    return hit ? { ...w, processId: id, cornerGroupParams: { ...cg, processId: id } } : w;
  });
}

function isObj(v: unknown) {
  return Boolean(v) && typeof v === "object" && !Array.isArray(v);
}

// dropIndex 拖到第 hover 行的上/下半，算出拿掉 from 后要插入的位置。
function dropIndex(hover: number, after: boolean, from: number) {
  let to = after ? hover + 1 : hover;
  if (from < to) to -= 1;
  return to;
}

// ProjectWeldEditor 工程改正文：焊道、工艺、点坐标；坐标 App 采集、后台手填。
export function ProjectWeldEditor({
  value,
  onChange,
  disabled,
  weldKind,
  templates,
  processOptions,
}: {
  value?: string;
  onChange?: (raw: string) => void;
  disabled?: boolean;
  weldKind?: string;
  templates: ProjectTpl[];
  processOptions?: ProcessOption[];
}) {
  const kind = weldKind || WELD_SINGLE;
  const welds = parseWelds(value);
  const [sel, setSel] = useState(0);
  const idx = welds.length === 0 ? 0 : Math.min(sel, welds.length - 1);
  const current = welds[idx];
  const emit = (next: Weld[]) => onChange?.(JSON.stringify(next));
  const patch = (i: number, next: Weld) => {
    const rows = welds.slice();
    rows[i] = next;
    emit(rows);
  };
  const add = (arc = false) => {
    const item = emptyWeld(kind, templates, welds.length, arc);
    if (kind === WELD_TBAR && welds[0]) item.gapBands = asArr(welds[0].gapBands);
    const rows = [...welds, item];
    emit(rows);
    setSel(rows.length - 1);
  };
  const move = (from: number, to: number) => {
    if (from === to || to < 0 || to >= welds.length) return;
    const rows = welds.slice();
    const [hit] = rows.splice(from, 1);
    rows.splice(to, 0, hit);
    emit(rows);
    setSel(to);
  };
  const remove = (i: number) => {
    emit(welds.filter((_, j) => j !== i));
  };
  const [dragFrom, setDragFrom] = useState<number | null>(null);
  const [dropAt, setDropAt] = useState<{ i: number; after: boolean } | null>(null);
  const skipClick = useRef(false);
  const dragFromRef = useRef<number | null>(null);
  const canDrag = !disabled && welds.length > 1;
  const beginDrag = (i: number, e: DragEvent) => {
    dragFromRef.current = i;
    setDragFrom(i);
    skipClick.current = false;
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", String(i));
  };
  const hoverRow = (i: number, e: DragEvent) => {
    if (dragFromRef.current == null) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = "move";
    const box = (e.currentTarget as HTMLElement).getBoundingClientRect();
    setDropAt({ i, after: e.clientY > box.top + box.height / 2 });
  };
  const dropRow = (i: number, e: DragEvent) => {
    e.preventDefault();
    const from = dragFromRef.current ?? Number(e.dataTransfer.getData("text/plain"));
    const box = (e.currentTarget as HTMLElement).getBoundingClientRect();
    const after = e.clientY > box.top + box.height / 2;
    dragFromRef.current = null;
    setDragFrom(null);
    setDropAt(null);
    if (!Number.isFinite(from)) return;
    const to = dropIndex(i, after, from);
    if (from !== to) skipClick.current = true;
    move(from, to);
  };
  const endDrag = () => {
    dragFromRef.current = null;
    setDragFrom(null);
    setDropAt(null);
  };
  const pickRow = (i: number) => {
    if (skipClick.current) {
      skipClick.current = false;
      return;
    }
    setSel(i);
  };

  const hasWeld = Boolean(current);
  return (
    <div className="weld-editor">
      <div className="weld-editor-list" onDragEnd={endDrag}>
        {disabled ? null : (
          <div className="weld-editor-list-bar">
            {kind === WELD_MULTI ? (
              <>
                <Button size="small" onClick={() => add(false)}>
                  添加直线焊道
                </Button>
                <Button size="small" onClick={() => add(true)}>
                  添加圆弧焊道
                </Button>
              </>
            ) : (
              <Button size="small" onClick={() => add()}>
                添加焊道
              </Button>
            )}
            <Popconfirm
              title={`删除「${str(welds[idx]?.name) || `焊道 ${idx + 1}`}」？`}
              description="点位和工艺绑定一起删掉；不保存就不生效。"
              okText="删除"
              okButtonProps={{ danger: true }}
              disabled={!hasWeld}
              onConfirm={() => remove(idx)}
            >
              <Button size="small" danger disabled={!hasWeld}>
                {kind === WELD_MULTI ? "删除多层焊道" : "删除焊道"}
              </Button>
            </Popconfirm>
          </div>
        )}
        {welds.length === 0 ? (
          <Typography.Text type="secondary" style={{ display: "block", padding: 12 }}>
            还没有焊道
          </Typography.Text>
        ) : (
          welds.map((w, i) => (
            <div
              key={str(w.id) || i}
              role="button"
              tabIndex={0}
              className={`weld-editor-item${i === idx ? " is-on" : ""}${dragFrom === i ? " is-drag" : ""}${dropAt?.i === i ? (dropAt.after ? " is-drop-after" : " is-drop-before") : ""}`}
              onClick={() => pickRow(i)}
              onKeyDown={(e) => {
                if (e.key === "Enter" || e.key === " ") pickRow(i);
              }}
              onDragOver={canDrag ? (e) => hoverRow(i, e) : undefined}
              onDrop={canDrag ? (e) => dropRow(i, e) : undefined}
            >
              {canDrag ? (
                <span className="weld-editor-grip" draggable onDragStart={(e) => beginDrag(i, e)} onClick={(e) => e.stopPropagation()}>
                  <HolderOutlined />
                </span>
              ) : null}
              <span style={{ flex: 1, minWidth: 0 }}>
                <Typography.Text ellipsis>{str(w.name) || `焊道 ${i + 1}`}</Typography.Text>
              </span>
              <Typography.Text type="secondary">{isOn(w.isEnabled) || isOn(asObj(w.basePath).isEnabled) ? "启用" : "停用"}</Typography.Text>
            </div>
          ))
        )}
      </div>
      <div className="weld-editor-main">
        {!current ? (
          <Typography.Text type="secondary">从左边添加焊道。点坐标可在这里手填，App 里仍用机械臂采集。</Typography.Text>
        ) : (
          <Space direction="vertical" size={8} style={{ width: "100%" }}>
            <Typography.Text type="secondary">{weldKindLabel(kind)} · 点选后手填坐标；平板仍可用机械臂采集。</Typography.Text>
            <div>
              <Typography.Text type="secondary">名称</Typography.Text>
              <Input
                value={str(current.name)}
                disabled={disabled}
                onChange={(e) => patch(idx, { ...current, name: e.target.value })}
              />
            </div>
            {kind === WELD_MULTI ? (
              <MultiLayerPanel weld={current} disabled={disabled} processOptions={processOptions} onChange={(next) => patch(idx, next)} />
            ) : (
              <>
                <Space>
                  <span>启用</span>
                  <Switch
                    checked={isOn(current.isEnabled)}
                    disabled={disabled}
                    onChange={(on) => patch(idx, { ...current, isEnabled: on })}
                  />
                </Space>
                {kind === WELD_TBAR ? null : (
                  <div>
                    <Typography.Text type="secondary">工艺</Typography.Text>
                    {processSelect(str(current.processId), processOptions, disabled, (id) => emit(withWeldProcess(welds, idx, id)))}
                  </div>
                )}
                <ParamSlots
                  fields={paramFields(kind, templates)}
                  weld={current}
                  disabled={disabled}
                  onChange={(next) => patch(idx, kind === WELD_TBAR ? withLaserBase(next) : next)}
                />
                {/* 点数变了（如切激光示教补底1/底2、补占位点）就按正文里已顺延的 selectedPointIndex 重建，免得选中框挪到别的点上 */}
                <PointSlots
                  key={`${str(current.id)}:${readPoints(kind, current).length}`}
                  kind={kind}
                  weld={current}
                  disabled={disabled}
                  onChange={(next) => patch(idx, next)}
                />
                {kind === WELD_SINGLE ? (
                  <ExtraSlots
                    rows={asArr(current.extraProcesses).map(asObj)}
                    disabled={disabled}
                    processOptions={processOptions}
                    onChange={(rows) => patch(idx, { ...current, extraProcesses: rows })}
                  />
                ) : null}
                {kind === WELD_TBAR ? (
                  <BandSlots
                    rows={asArr(current.gapBands).map(asObj)}
                    disabled={disabled}
                    processOptions={processOptions}
                    onChange={(rows) => patch(idx, { ...current, gapBands: rows })}
                  />
                ) : null}
              </>
            )}
          </Space>
        )}
      </div>
    </div>
  );
}

// ParamSlots 焊道标量参数：按模版字段出控件，数值用数字框、枚举用下拉、开关用开关；没填过的显示模版缺省值。
function ParamSlots({
  fields,
  weld,
  disabled,
  onChange,
}: {
  fields: TemplateField[];
  weld: Weld;
  disabled?: boolean;
  onChange: (next: Weld) => void;
}) {
  if (fields.length === 0) return null;
  const valueOf = (f: TemplateField) => (weld[f.key] === undefined ? f.default : weld[f.key]);
  // 清空数字框给 null：不回写，失焦后显示回原值，和间隙带一致。
  const setNum = (f: TemplateField, v: number | null) => {
    if (v == null) return;
    onChange({ ...weld, [f.key]: v });
  };
  return (
    <div>
      <Typography.Text type="secondary">参数</Typography.Text>
      <Space wrap size={4} style={{ display: "flex", marginTop: 4 }}>
        {fields.map((f) => {
          const label = f.unit ? `${f.label}（${f.unit}）` : f.label;
          if (f.type === "bool") {
            return (
              <Space key={f.key} size={4}>
                <span>{f.label}</span>
                <Switch size="small" checked={isOn(valueOf(f))} disabled={disabled} onChange={(on) => onChange({ ...weld, [f.key]: on })} />
              </Space>
            );
          }
          if (kindOf(f) === "enum") {
            return (
              <Space key={f.key} size={4}>
                <span>{label}</span>
                <Select
                  size="small"
                  style={{ minWidth: 120 }}
                  value={str(valueOf(f))}
                  options={enumOptions(f).map((o) => ({ value: o, label: OPTION_NAMES[o] ?? o }))}
                  disabled={disabled}
                  onChange={(v: string) => onChange({ ...weld, [f.key]: v })}
                />
              </Space>
            );
          }
          if (isNumField(f)) {
            return (
              <InputNumber
                key={f.key}
                size="small"
                style={{ width: 200 }}
                addonBefore={label}
                step={0.1}
                value={num(valueOf(f))}
                disabled={disabled}
                onChange={(v) => setNum(f, v)}
              />
            );
          }
          return (
            <Input
              key={f.key}
              size="small"
              style={{ width: 200 }}
              addonBefore={label}
              value={str(valueOf(f))}
              disabled={disabled}
              onChange={(e) => onChange({ ...weld, [f.key]: e.target.value })}
            />
          );
        })}
      </Space>
    </div>
  );
}

const REF_KEYS: { key: string; label: string; needArc?: boolean }[] = [
  { key: "refPointX1", label: "X1" },
  { key: "refPointZ1", label: "Z1" },
  { key: "refPointXMiddle", label: "X中", needArc: true },
  { key: "refPointZMiddle", label: "Z中", needArc: true },
  { key: "refPointXEnd", label: "X2" },
  { key: "refPointZEnd", label: "Z2" },
];

function refFilled(weld: Weld, key: string) {
  return hasPose(asObj(weld[key]));
}

function MultiLayerPanel({
  weld,
  disabled,
  processOptions,
  onChange,
}: {
  weld: Weld;
  disabled?: boolean;
  processOptions?: ProcessOption[];
  onChange: (next: Weld) => void;
}) {
  const [passSel, setPassSel] = useState(-1);
  const [refKey, setRefKey] = useState<string | null>(null);
  const base = asObj(weld.basePath);
  const points = readPoints(WELD_MULTI, weld);
  const hasArc = points.some((p) => str(p.type) === "ARC_MIDDLE");
  const passes = asArr(weld.passes).map(asObj);
  const onBase = passSel < 0;
  const pickBase = () => {
    setPassSel(-1);
  };

  return (
    <>
      <div className={`weld-editor-layer${onBase ? " is-on" : ""}`} onClick={pickBase}>
        <Typography.Text strong>基准层 (第1道)</Typography.Text>
        <div style={{ marginTop: 6 }}>
          <Typography.Text type="secondary">工艺</Typography.Text>
          {processSelect(str(base.processId), processOptions, disabled, (id) =>
            onChange({ ...weld, basePath: { ...base, processId: id } }),
          )}
        </div>
        <Space style={{ marginTop: 6 }}>
          <span>焊接</span>
          <Switch
            size="small"
            checked={isOn(base.isEnabled)}
            disabled={disabled}
            onChange={(on) => {
              onChange({ ...weld, isEnabled: on, basePath: { ...base, isEnabled: on } });
            }}
          />
          <Typography.Text type="secondary">{isOn(base.isEnabled) ? "焊接" : "跳过"}</Typography.Text>
        </Space>
        {isOn(base.isEnabled) ? (
          <>
            <PointSlots
              key={str(weld.id)}
              kind={WELD_MULTI}
              weld={weld}
              disabled={disabled}
              locked={!onBase}
              onChange={(next) => {
                setPassSel(-1);
                setRefKey(null);
                onChange(next);
              }}
            />
            <RefSlots
              weld={weld}
              hasArc={hasArc}
              selected={onBase ? refKey : null}
              disabled={disabled || !onBase}
              onSelect={(key) => {
                setPassSel(-1);
                setRefKey(key);
              }}
              onChange={onChange}
            />
          </>
        ) : null}
      </div>
      <PassSlots
        rows={passes}
        selected={passSel}
        disabled={disabled}
        processOptions={processOptions}
        onSelect={(i) => {
          setPassSel(i);
          setRefKey(null);
        }}
        onChange={(rows) => {
          onChange({ ...weld, passes: rows });
          if (passSel >= rows.length) setPassSel(-1);
        }}
      />
    </>
  );
}

function RefSlots({
  weld,
  hasArc,
  selected,
  disabled,
  onSelect,
  onChange,
}: {
  weld: Weld;
  hasArc: boolean;
  selected: string | null;
  disabled?: boolean;
  onSelect: (key: string) => void;
  onChange: (next: Weld) => void;
}) {
  const keys = REF_KEYS.filter((r) => !r.needArc || hasArc);
  const cur = selected ? asObj(asObj(weld[selected]).pose) : {};
  const { edit, forget } = usePoseEdit();
  const refId = `${str(weld.id)}:${selected}`;
  return (
    <div>
      <Typography.Text type="secondary">参考点 · 选中后手填坐标</Typography.Text>
      <div className="weld-editor-points">
        {keys.map((r) => {
          const on = selected === r.key;
          const set = refFilled(weld, r.key);
          const color = "#9e9e9e";
          return (
            <button
              key={r.key}
              type="button"
              className={`weld-editor-pt${on ? " is-on" : ""}${set ? " has-pose" : ""}`}
              style={on ? { color, borderColor: color, background: "#fff" } : { background: color, borderColor: color }}
              onClick={() => onSelect(r.key)}
            >
              {r.label}
              {set ? " ✓" : ""}
            </button>
          );
        })}
      </div>
      {selected ? (
        <div className="weld-editor-pose">
          {POSE_FIELDS.map((f) => (
            <InputNumber
              key={f.key}
              size="small"
              addonBefore={f.label}
              disabled={disabled}
              value={cur[f.key] == null ? null : num(cur[f.key])}
              onChange={(v) => {
                const next = edit(refId, asObj(weld[selected]), f.key, v, { jointAngles: [] });
                if (next) onChange({ ...weld, [selected]: next });
              }}
            />
          ))}
          {disabled ? null : (
            <Button
              size="small"
              disabled={Object.keys(cur).length === 0}
              onClick={() => {
                forget(refId);
                onChange({ ...weld, [selected]: null });
              }}
            >
              清除坐标
            </Button>
          )}
        </div>
      ) : null}
    </div>
  );
}

function PointSlots({
  kind,
  weld,
  disabled,
  locked,
  onChange,
}: {
  kind: string;
  weld: Weld;
  disabled?: boolean;
  locked?: boolean;
  onChange: (next: Weld) => void;
}) {
  const points = readPoints(kind, weld);
  // T 排四点示教不列底1、底2；点仍留在正文里，切回激光示教就回来。
  const shown = (pt: Weld) => kind !== WELD_TBAR || tbarPointShown(weld, str(pt.type));
  const stored = points.length === 0 ? 0 : Math.min(Math.max(0, num(pointHost(kind, weld).selectedPointIndex)), points.length - 1);
  const [pick, setPick] = useState(stored);
  const clamped = points.length === 0 ? 0 : Math.min(pick, points.length - 1);
  // 选中的点被藏起来时落到第一个看得见的点，免得停在看不见的按钮上。
  const sel = points[clamped] && !shown(points[clamped]) ? Math.max(0, points.findIndex(shown)) : clamped;
  const current = points[sel];
  const pose = asObj(current?.pose);
  const { edit, forget } = usePoseEdit();
  const ptId = str(current?.id) || String(sel);
  const typ = current ? str(current.type) : "";
  const canDrop = typ === "MIDDLE" || typ === "ARC_MIDDLE";
  const canInsert = kind !== WELD_TBAR;
  const frozen = disabled || locked;
  const setSel = (i: number) => {
    setPick(i);
    if (!disabled) onChange(writePoints(kind, weld, points, i));
  };
  const setPts = (next: Weld[], i = sel) => {
    setPick(i);
    onChange(writePoints(kind, weld, next, i));
  };
  const patchPt = (next: Weld) => setPts(points.map((p, i) => (i === sel ? next : p)));
  const insertBeforeEnd = (type: string) => {
    const end = points.findIndex((p) => str(p.type) === "END");
    if (end <= 0) return;
    const next = points.slice();
    next.splice(end, 0, emptyPoint(type));
    setPts(next, end);
  };
  const seed = () => {
    if (kind === WELD_MULTI) {
      const arc = points.some((p) => str(p.type) === "ARC_MIDDLE");
      const pts = [emptyPoint("START_SAFE"), emptyPoint("START")];
      if (arc) pts.push(emptyPoint("ARC_MIDDLE"));
      pts.push(emptyPoint("END"), emptyPoint("END_SAFE"));
      setPts(pts, 0);
      return;
    }
    if (kind === WELD_TBAR) {
      setPts(tbarPoints(), 0);
      return;
    }
    setPts([emptyPoint("START_SAFE"), emptyPoint("START"), emptyPoint("END"), emptyPoint("END_SAFE")], 0);
  };

  return (
    <div>
      <Typography.Text type="secondary">点列 · 选中后手填坐标</Typography.Text>
      {points.length === 0 ? (
        <div style={{ marginTop: 4 }}>
          <Typography.Text type="secondary">还没有点。</Typography.Text>
          {disabled ? null : (
            <Button size="small" style={{ marginLeft: 8 }} onClick={seed}>
              补占位点
            </Button>
          )}
        </div>
      ) : (
        <>
          <div className="weld-editor-points">
            {points.map((pt, i) => {
              if (!shown(pt)) return null;
              const color = POINT_COLORS[str(pt.type)] || "#607d8b";
              const on = i === sel;
              return (
                <button
                  key={str(pt.id) || i}
                  type="button"
                  className={`weld-editor-pt${on ? " is-on" : ""}${hasPose(pt) ? " has-pose" : ""}`}
                  style={on ? { color, borderColor: color, background: "#fff" } : { background: color, borderColor: color }}
                  onClick={() => setSel(i)}
                >
                  {pointName(str(pt.type))}
                  {hasPose(pt) ? " ✓" : ""}
                </button>
              );
            })}
          </div>
          {canInsert && !frozen ? (
            <Space wrap size={4} style={{ marginTop: 6 }}>
              <Button size="small" onClick={() => insertBeforeEnd("MIDDLE")}>
                添加中间点
              </Button>
              <Button size="small" onClick={() => insertBeforeEnd("ARC_MIDDLE")}>
                添加圆弧点
              </Button>
              <Button size="small" danger disabled={!canDrop} onClick={() => setPts(points.filter((_, i) => i !== sel), Math.max(0, sel - 1))}>
                删除中间点
              </Button>
            </Space>
          ) : null}
          {current ? (
            <div className="weld-editor-pose">
              {POSE_FIELDS.map((f) => (
                <InputNumber
                  key={f.key}
                  size="small"
                  addonBefore={f.label}
                  disabled={frozen}
                  value={pose[f.key] == null ? null : num(pose[f.key])}
                  // 手填的点没有关节，写空数组不留 null：示教器按圆弧终点关节是否为 null 决定能不能走圆弧。
                  onChange={(v) => {
                    const next = edit(ptId, current, f.key, v, { jointAngles: [], scanPose: null, scanJoints: null });
                    if (next) patchPt(next);
                  }}
                />
              ))}
              {frozen ? null : (
                <Button
                  size="small"
                  disabled={Object.keys(pose).length === 0}
                  onClick={() => {
                    forget(ptId);
                    patchPt({ ...current, pose: null, jointAngles: null, scanPose: null, scanJoints: null });
                  }}
                >
                  清除坐标
                </Button>
              )}
            </div>
          ) : null}
        </>
      )}
    </div>
  );
}

function ExtraSlots({
  rows,
  disabled,
  processOptions,
  onChange,
}: {
  rows: Weld[];
  disabled?: boolean;
  processOptions?: ProcessOption[];
  onChange: (rows: Weld[]) => void;
}) {
  return (
    <div>
      <Typography.Text type="secondary">附加工艺</Typography.Text>
      {rows.map((row, i) => (
        <div key={str(row.id) || i} className="weld-editor-extra">
          <div className="weld-editor-extra-pick">
            {processSelect(str(row.processId), processOptions, disabled, (id) => onChange(rows.map((r, j) => (j === i ? { ...r, processId: id } : r))))}
          </div>
          <Switch
            size="small"
            checked={isOn(row.isEnabled)}
            disabled={disabled}
            onChange={(on) => onChange(rows.map((r, j) => (j === i ? { ...r, isEnabled: on } : r)))}
          />
          {disabled ? null : (
            <Button size="small" type="text" danger onClick={() => onChange(rows.filter((_, j) => j !== i))}>
              删
            </Button>
          )}
        </div>
      ))}
      {disabled ? null : (
        <Button size="small" style={{ marginTop: 4 }} onClick={() => onChange([...rows, { id: newId(), processId: "", isEnabled: true }])}>
          添加附加工艺
        </Button>
      )}
    </div>
  );
}

function PassSlots({
  rows,
  selected = -1,
  disabled,
  processOptions,
  onSelect,
  onChange,
}: {
  rows: Weld[];
  selected?: number;
  disabled?: boolean;
  processOptions?: ProcessOption[];
  onSelect?: (i: number) => void;
  onChange: (rows: Weld[]) => void;
}) {
  const patch = (i: number, next: Weld) => onChange(rows.map((r, j) => (j === i ? next : r)));
  const add = () => {
    onChange([...rows, { id: newId(), name: `第 ${rows.length + 1} 道`, processId: "", isEnabled: true, isCompleted: false, valX: 0, valYLeft: 0, valYRight: 0, valZ: 0, valR: 0 }]);
  };
  return (
    <div>
      <Typography.Text strong>填充层</Typography.Text>
      {rows.map((row, i) => (
        <div key={str(row.id) || i} className={`weld-editor-pass${i === selected ? " is-on" : ""}`} onClick={() => onSelect?.(i)}>
          <Space wrap>
            <Input
              size="small"
              style={{ width: 140 }}
              value={str(row.name)}
              disabled={disabled}
              onChange={(e) => patch(i, { ...row, name: e.target.value })}
            />
            <Switch
              size="small"
              checked={isOn(row.isEnabled)}
              disabled={disabled}
              onChange={(on) => patch(i, { ...row, isEnabled: on })}
            />
            <Typography.Text type="secondary">{isOn(row.isEnabled) ? "焊接" : "跳过"}</Typography.Text>
            {disabled ? null : (
              // 确认框按 React 树冒泡，包一层挡住，免得点按钮或确认时顺带选中这一层。
              <span onClick={(e) => e.stopPropagation()}>
                <Popconfirm
                  title={`删除「${str(row.name) || `第 ${i + 1} 道`}」？`}
                  okText="删除"
                  okButtonProps={{ danger: true }}
                  onConfirm={() => {
                    onChange(rows.filter((_, j) => j !== i));
                    onSelect?.(-1);
                  }}
                >
                  <Button size="small" type="text" danger>
                    删除焊道层
                  </Button>
                </Popconfirm>
              </span>
            )}
          </Space>
          <div style={{ marginTop: 4 }}>{processSelect(str(row.processId), processOptions, disabled, (id) => patch(i, { ...row, processId: id }))}</div>
          {isOn(row.isEnabled) ? (
            <Space wrap size={4} style={{ marginTop: 4 }}>
              {(["valX", "valYLeft", "valYRight", "valZ", "valR"] as const).map((key) => (
                <InputNumber
                  key={key}
                  size="small"
                  addonBefore={key === "valX" ? "X" : key === "valYLeft" ? "Y左" : key === "valYRight" ? "Y右" : key === "valZ" ? "Z" : "R"}
                  value={num(row[key])}
                  disabled={disabled}
                  // 清空时给 null：不回写，失焦后显示回原值，和间隙带一致。
                  onChange={(v) => {
                    if (v != null) patch(i, { ...row, [key]: v });
                  }}
                />
              ))}
            </Space>
          ) : null}
        </div>
      ))}
      {disabled ? null : (
        <Button size="small" style={{ marginTop: 4 }} onClick={add}>
          添加焊道层
        </Button>
      )}
    </div>
  );
}

// badGapBands 找出最小间隙大于最大间隙的间隙带，保存前拦下；正文不是焊道数组时不管，交给其他校验。
export function badGapBands(content: unknown): string | null {
  if (typeof content !== "string" || !content) return null;
  let welds: unknown;
  try {
    welds = JSON.parse(content);
  } catch {
    return null;
  }
  if (!Array.isArray(welds)) return null;
  for (const [wi, w] of welds.entries()) {
    const weld = asObj(w);
    for (const [bi, b] of asArr(weld.gapBands).entries()) {
      const band = asObj(b);
      if (num(band.minGap) > num(band.maxGap)) return `「${str(weld.name) || `焊道 ${wi + 1}`}」第 ${bi + 1} 条间隙带最小值大于最大值`;
    }
  }
  return null;
}

// badPoses 找出坐标只填了一部分的点和参考点，保存前拦下：缺的分量补 0 会被示教器当成采到的目标点。
export function badPoses(content: string): string | null {
  for (const [wi, weld] of parseWelds(content).entries()) {
    const points = [...asArr(weld.points), ...asArr(asObj(weld.basePath).points)].map(asObj);
    const spots = [
      ...points.map((p) => ({ name: pointName(str(p.type)), pose: asObj(p.pose) })),
      ...REF_KEYS.map((r) => ({ name: `参考点 ${r.label}`, pose: asObj(asObj(weld[r.key]).pose) })),
    ];
    for (const { name, pose } of spots) {
      const missing = poseMissing(pose);
      if (Object.keys(pose).length > 0 && missing.length > 0) return `「${str(weld.name) || `焊道 ${wi + 1}`}」${name}的坐标没填全，还差 ${missing.join("、")}`;
    }
  }
  return null;
}

function BandSlots({
  rows,
  disabled,
  processOptions,
  onChange,
}: {
  rows: Weld[];
  disabled?: boolean;
  processOptions?: ProcessOption[];
  onChange: (rows: Weld[]) => void;
}) {
  const patch = (i: number, next: Weld) => onChange(rows.map((r, j) => (j === i ? next : r)));
  // 清空时 InputNumber 给 null：不回写，免得立刻填回默认值后接着输入变成 12、05；失焦后显示回原值。
  const patchNum = (i: number, row: Weld, key: "minGap" | "maxGap" | "layer", v: number | null) => {
    if (v == null) return;
    patch(i, { ...row, [key]: key === "layer" ? Math.round(v) : v });
  };
  return (
    <div>
      <Typography.Text type="secondary">间隙带</Typography.Text>
      {rows.map((row, i) => (
        <div key={i} className="weld-editor-pass">
          <Space wrap size={4}>
            <InputNumber size="small" style={{ width: 110 }} addonBefore="最小" min={0} step={0.1} value={num(row.minGap)} disabled={disabled} onChange={(v) => patchNum(i, row, "minGap", v)} />
            <InputNumber size="small" style={{ width: 110 }} addonBefore="最大" min={0} step={0.1} value={num(row.maxGap)} disabled={disabled} onChange={(v) => patchNum(i, row, "maxGap", v)} />
            <InputNumber size="small" style={{ width: 90 }} addonBefore="层" min={1} precision={0} value={num(row.layer) || 1} disabled={disabled} onChange={(v) => patchNum(i, row, "layer", v)} />
            {disabled ? null : (
              <Popconfirm title="删除这条间隙带？" okText="删除" okButtonProps={{ danger: true }} onConfirm={() => onChange(rows.filter((_, j) => j !== i))}>
                <Button size="small" type="text" danger>
                  删
                </Button>
              </Popconfirm>
            )}
            {num(row.minGap) > num(row.maxGap) ? <Typography.Text type="danger">最小大于最大</Typography.Text> : null}
          </Space>
          <div style={{ marginTop: 4 }}>
            <Typography.Text type="secondary">打底</Typography.Text>
            {processSelect(str(row.rootProcessId), processOptions, disabled, (id) => patch(i, { ...row, rootProcessId: id }))}
          </div>
          <div style={{ marginTop: 4 }}>
            <Typography.Text type="secondary">盖面</Typography.Text>
            {processSelect(capIds(row)[0] ?? "", processOptions, disabled, (id) => patch(i, withFirstCap(row, id)))}
            {capIds(row).length > 1 ? <Typography.Text type="secondary">另有盖面 {capIds(row).length - 1} 道，在示教器上改</Typography.Text> : null}
          </div>
        </div>
      ))}
      {disabled ? null : (
        <Button size="small" style={{ marginTop: 4 }} onClick={() => onChange([...rows, { minGap: 0, maxGap: 0, layer: 1, rootProcessId: "", capProcessId: "" }])}>
          添加间隙带
        </Button>
      )}
    </div>
  );
}
