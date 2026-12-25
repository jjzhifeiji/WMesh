import { cornerRefField, inferItemKind, inferProjectKinds, isRootItem, itemFields, refItemFields, selectedFields, DEFAULT_TEMPLATES, itemExtra, lookupTemplate, templatesFromKinds, type ProjectItemTemplate } from "./projectKinds";
import { newId } from "@/shared/id";

export type FieldType = "string" | "number" | "bool" | "object" | "array" | "process";

export type Kind = "string" | "enum" | "object" | "array" | "process";

export type TemplateField = {
  key: string; // JSON 键
  label: string; // 给人看的名字
  type: FieldType; // string 文本；process 工艺引用；有 options 为枚举；number/bool 为旧值
  unit?: string; // 单位
  required?: boolean; // 表单是否必填
  default?: unknown; // 缺省值
  options?: string[]; // 枚举取值
  fields?: TemplateField[]; // object 子字段
  items?: TemplateField; // array 元素
  nullable?: boolean; // 可空：正文没有就不补，显式空就留空；没采的点不补零位姿。工艺槽不能可空
};

export type ProjectItemSchema = {
  id: string; // 这份模版的身份
  name: string; // 给人看的名称
  fields: TemplateField[]; // 这份自己的字段
};

export type ContentSchema = {
  root: "object" | "array"; // 根类型
  fields?: TemplateField[]; // 工艺：根对象字段
  item?: TemplateField; // 旧工程表：一条焊缝的字段
  kinds?: string[]; // 旧工程：种类表
  templates?: ProjectItemTemplate[]; // 旧工程：种类登记簿
  projectItems?: ProjectItemSchema[]; // 工程：各份独立字段表
};

// projectContentSchema 把已收/当前各份工程模版收成焊缝数组编辑器用的表。
export function projectContentSchema(rows: { id: string; name?: string; schema?: ContentSchema }[]): ContentSchema {
  return {
    root: "array",
    projectItems: rows.map((r) => ({ id: r.id, name: r.name ?? "", fields: r.schema?.fields ?? [] })),
  };
}

export function kindOf(field: TemplateField): Kind {
  if (field.type === "process") return "process";
  if (field.type === "object" || field.type === "array") return field.type;
  if (field.type === "bool" || (field.options && field.options.length > 0)) return "enum";
  if (field.key === "processId" && field.type === "string") return "process";
  return "string";
}

// isProcessRef 类型为工艺即引用；旧模版键 processId 的文本同样算。
export function isProcessRef(field: TemplateField): boolean {
  return kindOf(field) === "process";
}

export function enumOptions(field: TemplateField): string[] {
  if (field.options?.length) return field.options;
  if (field.type === "bool") return ["否", "是"];
  return [];
}

// enumValue 下拉要显示的值：没填显示默认项；填了但不在选项里的按原值交回，不能拿默认项冒充。
export function enumValue(field: TemplateField, value: unknown): string {
  if (typeof value === "boolean") return value ? "是" : "否";
  const s = textOf(value);
  if (field.type === "bool" && (s === "true" || s === "false")) return s === "true" ? "是" : "否";
  return s || enumDefault(field);
}

export function enumDefault(field: TemplateField): string {
  const opts = enumOptions(field);
  if (typeof field.default === "boolean") return field.default ? "是" : "否";
  const s = field.default == null ? "" : String(field.default);
  if (opts.includes(s)) return s;
  return opts[0] ?? "";
}

export function textOf(value: unknown): string {
  if (value == null) return "";
  if (typeof value === "number" || typeof value === "boolean" || typeof value === "string") return String(value);
  return "";
}

export function parseText(raw: string): string | number {
  if (/^-?(?:0|[1-9]\d*)(?:\.\d+)?$/.test(raw)) return Number(raw);
  return raw;
}

// isNumText 示教器读得出数的写法；全角数字、中文逗号、夹字母的都读不出。
function isNumText(value: unknown): boolean {
  const s = textOf(value);
  return /^ *[+-]?(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)? *$/i.test(s) && Number.isFinite(Number(s));
}

// isNumField 模版里数值参数按文本存类型，靠缺省值是数或带单位认出来；带单位但缺省写的是文字的仍算文字。
export function isNumField(field: TemplateField): boolean {
  if (field.type === "number" || typeof field.default === "number") return true;
  return Boolean(field.unit) && (textOf(field.default).trim() === "" || isNumText(field.default));
}

// isIdentityField 焊道/点/路径自己的身份，添加时已生成，不用填，表单里也不显示。
export function isIdentityField(field: TemplateField): boolean {
  return (field.key === "id" || field.key === "kind" || field.key === "templateId") && kindOf(field) === "string";
}

// contentProblem 保存前查工艺正文：数值空着或不是数、必填的空着，点出字段名；没问题给 null。
// 示教器读不出数就悄悄换成内置默认值去焊，所以要在保存时拦。模版自己没给缺省值又不是必填的数值可以空着。
// original 是打开时的正文：它本来就没有的键不是这次弄丢的，不拦。新建没有 original，服务端会按模版套一遍，照套完的结果查。
export function contentProblem(raw: string, schema: ContentSchema | null, original?: string): string | null {
  if (!schema || schema.root !== "object") return null;
  const blank: string[] = [];
  const wrong: string[] = [];
  const outside: string[] = [];
  const checkFields = (fields: TemplateField[], value: unknown, old: unknown, path: string) => {
    const obj = recordOf(value);
    const was = recordOf(old);
    for (const f of fields) {
      let v = obj?.[f.key];
      if (v === undefined && was && was[f.key] === undefined) continue;
      // 新建时贴进来的正文缺的键，服务端用模版缺省值补上。
      if (v === undefined && original === undefined) v = defaultField(f);
      check(f, v, was?.[f.key], path + (f.label || f.key));
    }
  };
  const check = (field: TemplateField, value: unknown, old: unknown, name: string) => {
    if (value == null && field.nullable) return;
    const kind = kindOf(field);
    if (kind === "object") {
      checkFields(field.fields ?? [], value, old, `${name} · `);
      return;
    }
    if (kind === "array") {
      const item = field.items;
      if (!item || !Array.isArray(value)) return;
      value.forEach((el, i) => check(item, el, Array.isArray(old) ? old[i] : undefined, `${name} · ${item.label || item.key} ${i + 1}`));
      return;
    }
    if (kind === "enum") {
      // 下拉空着时显示默认项，不查。新建时选项外的值会被服务端悄悄换成默认项，和框里显示的不一样，要拦；改旧工艺原样存，不拦。
      if (original === undefined && !enumOptions(field).includes(enumValue(field, value))) outside.push(name);
      return;
    }
    // 身份键表单里不显示，不查。
    if (isIdentityField(field)) return;
    const isNum = isNumField(field);
    if (textOf(value).trim() === "") {
      if (field.nullable) return;
      if (field.required || (isNum && textOf(field.default).trim() !== "")) blank.push(name);
      return;
    }
    if (isNum && !isNumText(value)) wrong.push(name);
  };
  checkFields(schema.fields ?? [], parseContent(raw, schema), original === undefined ? undefined : parseContent(original, schema), "");
  const parts: string[] = [];
  if (blank.length) parts.push(`${blank.join("、")}不能为空`);
  if (wrong.length) parts.push(`${wrong.join("、")}须填数字`);
  if (outside.length) parts.push(`${outside.join("、")}的值不在模版选项里，请重选`);
  return parts.length ? parts.join("；") : null;
}

function recordOf(v: unknown): Record<string, unknown> | undefined {
  return v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : undefined;
}

export function defaultValue(schema: ContentSchema): unknown {
  if (schema.root === "array") return [];
  return objectFromFields(schema.fields ?? []);
}

// asProjectSchema 工程一律按命名模版；旧种类表转成命名份。
export function asProjectSchema(schema: ContentSchema | null): ContentSchema | null {
  if (!schema) return null;
  if (Array.isArray(schema.templates)) return { root: "array", templates: schema.templates };
  if (schema.kinds?.length) return { root: "array", templates: templatesFromKinds(schema.kinds) };
  if (schema.item) return { root: "array", templates: DEFAULT_TEMPLATES };
  return { root: "array", templates: [] };
}

export function defaultField(field: TemplateField): unknown {
  // 可空字段缺省就是空，不补零值冒充已采。
  if (field.nullable && kindOf(field) !== "process") return null;
  if (field.type === "bool") {
    return field.default === true || field.default === "是" || field.default === "true";
  }
  switch (kindOf(field)) {
    case "enum":
      return enumDefault(field);
    case "process":
      return typeof field.default === "string" ? field.default : "";
    case "string":
      if (field.key === "id") return newId(); // 设备侧身份不必手填
      if (typeof field.default === "number") return field.default;
      return typeof field.default === "string" ? field.default : "";
    case "object":
      return objectFromFields(field.fields ?? []);
    case "array":
      return [];
    default:
      return null;
  }
}

export function defaultItem(kind: string, extra: boolean, templateId?: string): Record<string, unknown> {
  const out = objectFromFields(itemFields(kind, extra));
  out.kind = kind;
  if (templateId) out.templateId = templateId;
  return out;
}

export function defaultItemFromFields(fields: TemplateField[], templateId: string): Record<string, unknown> {
  const out = objectFromFields(fields);
  out.templateId = templateId;
  return out;
}

// objectFromFields 按字段表补缺省；可空字段不写键，和后端套用一致，新建的点不带零位姿。
function objectFromFields(fields: TemplateField[]): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const f of fields) {
    if (f.nullable && kindOf(f) !== "process") continue;
    out[f.key] = defaultField(f);
  }
  return out;
}

// collectProcessIds 按模版抽出工艺引用；无模版时仍认 processId。
export function collectProcessIds(value: unknown, schema?: ContentSchema | null): string[] {
  const ids: string[] = [];
  const seen = new Set<string>();
  const add = (val: unknown) => {
    if (typeof val !== "string") return;
    const id = val.trim();
    if (id && !seen.has(id)) {
      seen.add(id);
      ids.push(id);
    }
  };
  const walkField = (field: TemplateField, v: unknown) => {
    if (isProcessRef(field)) {
      add(v);
      return;
    }
    const k = kindOf(field);
    if (k === "object") {
      walkObject(field.fields ?? [], v);
      return;
    }
    if (k === "array") {
      const item = field.items ?? { key: "item", label: "项", type: "string" as const };
      if (Array.isArray(v)) v.forEach((el) => walkField(item, el));
    }
  };
  const walkObject = (fields: TemplateField[], v: unknown) => {
    if (!v || typeof v !== "object" || Array.isArray(v)) return;
    const obj = v as Record<string, unknown>;
    for (const f of fields) walkField(f, obj[f.key]);
  };
  if (schema) {
    if (schema.root === "array") {
      if (schema.projectItems) {
        const byId = new Map(schema.projectItems.map((t) => [t.id, t.fields]));
        const union: TemplateField[] = [];
        const seenKeys = new Set<string>();
        for (const t of schema.projectItems) {
          for (const f of t.fields) {
            if (seenKeys.has(f.key)) continue;
            seenKeys.add(f.key);
            union.push(f);
          }
        }
        if (Array.isArray(value)) {
          value.forEach((el) => {
            const id = el && typeof el === "object" && !Array.isArray(el) ? String((el as Record<string, unknown>).templateId ?? "") : "";
            walkObject(byId.get(id) ?? union, el);
            // 模版漏声明也照收：再按推断的种类走一遍标准工艺槽和包角工艺槽，单层带附加槽，重复的由 seen 去掉。
            walkObject(refItemFields(inferItemKind(el)), el);
          });
        }
      } else if (Array.isArray(schema.templates)) {
        if (Array.isArray(value)) {
          value.forEach((el) => {
            const t = lookupTemplate(schema.templates, el);
            if (t) walkObject([...itemFields(t.kind, itemExtra(t)), cornerRefField()], el);
          });
        }
      } else if (schema.kinds?.length) {
        const fields = [...selectedFields(schema.kinds), cornerRefField()];
        if (Array.isArray(value)) value.forEach((el) => walkObject(fields, el));
      } else {
        const item = schema.item ?? { key: "item", label: "项", type: "object" as const, fields: [] };
        if (Array.isArray(value)) value.forEach((el) => walkField(item, el));
      }
    } else {
      walkObject(schema.fields ?? [], value);
    }
    return ids;
  }
  const walk = (v: unknown) => {
    if (Array.isArray(v)) {
      v.forEach(walk);
      return;
    }
    if (!v || typeof v !== "object") return;
    for (const [k, val] of Object.entries(v as Record<string, unknown>)) {
      if ((k === "processId" || k === "rootProcessId" || k === "capProcessId") && typeof val === "string") {
        add(val);
        continue;
      }
      // 盖面 2、3… 存在数组里。
      if (k === "capProcessIds" && Array.isArray(val)) {
        val.forEach(add);
        continue;
      }
      walk(val);
    }
  };
  walk(value);
  return ids;
}

export function parseContent(raw: string | undefined, schema: ContentSchema | null): unknown {
  if (!schema) return raw ?? "";
  if (!raw?.trim()) return defaultValue(schema);
  try {
    return JSON.parse(raw) as unknown;
  } catch {
    return defaultValue(schema);
  }
}

// badContentJSON 有字段表时正文须是合法 JSON；空串与无字段表的不透明正文不算坏。
export function badContentJSON(raw: string | undefined, schema: ContentSchema | null): boolean {
  if (!schema || !raw) return false;
  try {
    JSON.parse(raw);
    return false;
  } catch {
    return true;
  }
}

export function encodeContent(value: unknown, schema: ContentSchema | null, fallback: string): string {
  if (!schema) return typeof value === "string" ? value : fallback;
  return JSON.stringify(dropProcessPath(value ?? defaultValue(schema)));
}

/** 写出前丢掉路径键。 */
function dropProcessPath(v: unknown): unknown {
  if (Array.isArray(v)) return v.map(dropProcessPath);
  if (!v || typeof v !== "object") return v;
  const out: Record<string, unknown> = {};
  for (const [k, val] of Object.entries(v as Record<string, unknown>)) {
    if (k === "processPath") continue;
    out[k] = dropProcessPath(val);
  }
  return out;
}

const KEY_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;
const MAX_DEPTH = 8;
const MAX_FIELDS = 200;

// contentFromSchema 按工艺/工程正文写出一份带默认值的 JSON。
export function contentFromSchema(schema: ContentSchema): unknown {
  if (schema.root === "array") {
    if (schema.templates?.length) {
      return schema.templates.map((t) => defaultItem(t.kind, itemExtra(t), t.id));
    }
    if (schema.kinds?.length) {
      const extra = (schema.kinds ?? []).includes("extra");
      return rootKindsOf(schema).map((kind) => defaultItem(kind, extra));
    }
    const item = schema.item ?? { key: "item", label: "项", type: "object" as const, fields: [] };
    return [defaultField(item)];
  }
  return objectFromFields(schema.fields ?? []);
}

function rootKindsOf(schema: ContentSchema): string[] {
  return (schema.kinds ?? []).filter(isRootItem);
}

// schemaFromJSON 只收工艺/工程正文；工程推断种类，不生成字段表。
export function schemaFromJSON(raw: string): ContentSchema {
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    throw new Error("不是合法 JSON");
  }
  if (isSchemaShape(parsed)) {
    throw new Error("请用工艺或工程的正文 JSON");
  }
  if (Array.isArray(parsed)) {
    if (parsed.length === 0) throw new Error("正文里没有焊缝");
    return { root: "array", templates: templatesFromKinds(inferProjectKinds(parsed)) };
  }
  const schema = inferSchema(parsed, 1);
  if (schema.root === "object" && (schema.fields?.length ?? 0) === 0) {
    throw new Error("正文里没有可用字段");
  }
  return schema;
}

function adoptFields(next: TemplateField[], prev: TemplateField[]): TemplateField[] {
  const map = new Map(prev.map((f) => [f.key, f]));
  return next.map((f) => adoptField(f, map.get(f.key)));
}

function adoptField(next: TemplateField, prev?: TemplateField): TemplateField {
  if (!prev) return next;
  const out: TemplateField = { ...next, label: prev.label || next.label };
  if (prev.unit) out.unit = prev.unit;
  if (prev.required) out.required = true;
  if (prev.type === "bool" && kindOf(next) !== "object" && kindOf(next) !== "array") {
    // 开关仍是开关：改成「否/是」文本枚举，示教器按布尔读会失败。
    out.type = "bool";
    const picked = enumValue(prev, next.default);
    out.default = picked === "是" || picked === "否" ? picked === "是" : defaultField(prev);
  } else if (kindOf(prev) === "enum" && kindOf(next) !== "object" && kindOf(next) !== "array") {
    out.type = "string";
    out.options = enumOptions(prev);
    const val = next.default;
    out.default = typeof val === "string" && out.options.includes(val) ? val : enumDefault(out);
  }
  if (kindOf(prev) === "process" && kindOf(next) !== "object" && kindOf(next) !== "array" && kindOf(next) !== "enum") {
    out.type = "process";
    delete out.options;
    out.default = typeof next.default === "string" ? next.default : "";
  }
  if (kindOf(next) === "object") out.fields = adoptFields(next.fields ?? [], prev.fields ?? []);
  if (kindOf(next) === "array" && next.items) out.items = adoptField(next.items, prev.items);
  return out;
}

// adoptSchema 导入正文时保留已有字段的中文名、单位、枚举。
export function adoptSchema(next: ContentSchema, prev: ContentSchema | null): ContentSchema {
  if (next.templates) return { root: "array", templates: next.templates };
  if (next.kinds?.length) return { root: "array", templates: templatesFromKinds(next.kinds) };
  if (!prev || next.root !== prev.root) return next;
  if (next.root === "object") return { root: "object", fields: adoptFields(next.fields ?? [], prev.fields ?? []) };
  if (next.item) return { root: "array", item: adoptField(next.item, prev.item) };
  return next;
}

// canonicalizeSchema 工艺写成 type=process；工程只留下种类表。
export function canonicalizeSchema(schema: ContentSchema): ContentSchema {
  if (Array.isArray(schema.templates)) return { root: "array", templates: schema.templates };
  if (schema.kinds?.length) return { root: "array", templates: templatesFromKinds(schema.kinds) };
  if (schema.root === "array") {
    return schema.item ? { root: "array", item: canonicalizeField(schema.item) } : schema;
  }
  return { root: "object", fields: (schema.fields ?? []).map(canonicalizeField) };
}

function canonicalizeField(field: TemplateField): TemplateField {
  if (kindOf(field) === "process") {
    const next: TemplateField = { ...field, type: "process", default: typeof field.default === "string" ? field.default : "" };
    delete next.nullable;
    delete next.options;
    delete next.fields;
    delete next.items;
    delete next.unit;
    return next;
  }
  const next: TemplateField = { ...field };
  if (kindOf(field) === "object") next.fields = (field.fields ?? []).map(canonicalizeField);
  if (kindOf(field) === "array" && field.items) next.items = canonicalizeField(field.items);
  return next;
}

function isSchemaShape(v: unknown): boolean {
  if (!v || typeof v !== "object" || Array.isArray(v)) return false;
  const o = v as { root?: unknown; fields?: unknown; item?: unknown; kinds?: unknown; templates?: unknown };
  if (o.root !== "object" && o.root !== "array") return false;
  return Array.isArray(o.fields) || Array.isArray(o.kinds) || Array.isArray(o.templates) || (o.item != null && typeof o.item === "object");
}

function inferSchema(v: unknown, depth: number): ContentSchema {
  if (Array.isArray(v)) return { root: "array", item: inferItem(v, depth) };
  if (v && typeof v === "object") return { root: "object", fields: inferFields(v as Record<string, unknown>, depth) };
  throw new Error("根必须是对象或数组");
}

function inferFields(obj: Record<string, unknown>, depth: number): TemplateField[] {
  const out: TemplateField[] = [];
  for (const [key, value] of Object.entries(obj)) {
    if (!KEY_RE.test(key) || out.length >= MAX_FIELDS) continue;
    out.push(inferField(key, key, value, depth));
  }
  return out;
}

function inferItem(arr: unknown[], depth: number): TemplateField {
  const sample = arr.find((el) => el != null);
  return inferField("item", "项", sample ?? "", depth);
}

function inferField(key: string, label: string, value: unknown, depth: number): TemplateField {
  if (depth > MAX_DEPTH) return { key, label, type: "string", default: "" };
  if (Array.isArray(value)) {
    return { key, label, type: "array", items: inferItem(value, depth + 1) };
  }
  if (value && typeof value === "object") {
    return { key, label, type: "object", fields: inferFields(value as Record<string, unknown>, depth + 1) };
  }
  if (key === "processId") {
    return { key, label: "工艺", type: "process", default: typeof value === "string" ? value : "" };
  }
  if (typeof value === "boolean") {
    return { key, label, type: "bool", default: value };
  }
  if (typeof value === "number") return { key, label, type: "string", default: value };
  return { key, label, type: "string", default: typeof value === "string" ? value : "" };
}
