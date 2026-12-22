import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, http } from "@/shared/api/client";
import { fpath } from "@/shared/auth/session";

export type AssetKind = "process" | "project";
export type AssetLevel = "factory" | "personal" | "platform";
export type AssetStatus = "draft" | "available" | "disabled";

export type AssetDep = {
  id: string; // 被依赖工艺稳定身份
  revision: number; // 钉死的工艺修订
  digest: string; // 当时该修订的摘要
};

export type Asset = {
  id: string; // 稳定身份
  kind: AssetKind; // process / project
  level: AssetLevel; // factory / personal
  name: string; // 显示名，不当身份
  code: string; // 只读编号，创建后不改
  status: AssetStatus; // draft / available / disabled
  copyable: boolean; // 平台级工艺是否可看可复制；厂端建的恒为是
  weldKind: string; // 作业类型：single / multilayer / tbar
  corner?: boolean; // 包角工艺：正文顶层 kind 为 cornerGeometry；工程恒为否
  templateId?: string; // 工艺种类：所属工艺模版的身份，随正文算；工程为空，还没判出的工艺也为空
  revision: number; // 当前修订
  digest: string; // SHA-256
  creatorId: string; // 创建人
  creatorLogin?: string; // 创建人登录名
  creatorDisplay?: string; // 创建人显示名
  factoryId: string; // 所属本厂
  sourceId: string | null; // 升档源身份
  sourceRevision: number | null; // 升档源修订
  deps: AssetDep[]; // 工艺必须空
  createdAt: string; // 创建时间
  updatedAt: string; // 最近升高修订的时间
  content?: string; // 保存厂级工程时服务端改写过的正文；没改写不带
  personalCopies?: PersonalCopy[]; // 保存厂级工程时新复制出的厂级工艺；没复制不带
};

// 保存厂级工程时，引用的个人工艺被复制成的那条厂级工艺。
export type PersonalCopy = {
  sourceId: string; // 被复制的个人工艺身份
  id: string; // 新厂级工艺身份
  code: string; // 新厂级工艺编号
  name: string; // 新厂级工艺显示名
  revision: number; // 新厂级工艺修订
};

export type CreateAssetInput = {
  kind: AssetKind;
  name: string;
  content: string;
  weldKind: string; // 作业类型
  deps?: AssetDep[];
  parentId?: string; // 目录文件夹；级别随它所在的树
};

export type FSNode = {
  id: string;
  name: string;
  parentId: string | null;
  nodeKind: "folder" | "file";
  assetKind: AssetKind;
  treeLevel: "platform" | "factory" | "personal";
  ownerId?: string | null;
  ownerName?: string;
  assetId?: string | null;
  asset?: Asset | null;
  createdAt: string;
  updatedAt: string;
};

export const fsKeys = {
  all: ["fs"] as const,
  kind: (kind: AssetKind) => ["fs", kind] as const,
};

export function useFS(kind: AssetKind) {
  return useQuery({
    queryKey: fsKeys.kind(kind),
    queryFn: ({ signal }) => http.get<FSNode[]>(fpath(`/fs?kind=${kind}`), signal),
    refetchInterval: 8000,
  });
}

function useFSMutation<TData, TVars>(mutationFn: (vars: TVars) => Promise<TData>) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn,
    // 成败都重拉目录，失败时服务端回收过的半截也能及时消失。
    onSettled: async () => {
      await qc.invalidateQueries({ queryKey: fsKeys.all });
      await qc.invalidateQueries({ queryKey: assetKeys.all });
      await qc.invalidateQueries({ queryKey: ["asset-content"] });
    },
  });
}

export function useCreateFSFolder() {
  return useFSMutation((input: { parentId: string; name: string }) => http.post<FSNode>(fpath("/fs/folders"), input));
}

export function useRenameFSNode() {
  return useFSMutation((input: { id: string; name: string }) => http.post<FSNode>(fpath(`/fs/${input.id}/rename`), { name: input.name }));
}

export function useMoveFSNode() {
  return useFSMutation((input: { id: string; parentId: string }) => http.post<FSNode>(fpath(`/fs/${input.id}/move`), { parentId: input.parentId }));
}

export function useCopyFSNode() {
  return useFSMutation((input: { id: string; parentId: string }) => http.post<FSNode>(fpath(`/fs/${input.id}/copy`), { parentId: input.parentId }));
}

// 删文件可带当前修订（别人刚改过回冲突）；只给节点 ID 时照旧删，文件夹不看修订。
export function useDeleteFSNode() {
  return useFSMutation((input: string | { id: string; expected?: number }) => {
    const { id, expected } = typeof input === "string" ? { id: input, expected: undefined } : input;
    return http.post(fpath(`/fs/${id}/delete`), expected ? { expected } : undefined);
  });
}

// 一次批量删除最多带的节点数，和服务端上限一致；文件夹里面的不算。
export const FS_BATCH_MAX = 1000;

// 批量删除被拒时带回的一个占用项：删不了的文件，和仍依赖它的工程名（只带前几个）。
export type FSBlocker = { name: string; code: string; usedBy: string[] };

// 批量删除：整批预检，有一个删不了就一个都不删。直接选中的文件带上页面看到的修订。
export function useDeleteFSNodes() {
  return useFSMutation((items: { nodeId: string; expected?: number }[]) => http.post(fpath("/fs/batch-delete"), { items }));
}

// 从批量删除的错误里取占用项；不是这类错误回 null。
export function fsBlockedOf(err: unknown): { blockers: FSBlocker[]; total: number } | null {
  if (!(err instanceof ApiError) || err.code !== "still referenced") return null;
  const d = err.data as { blockers?: FSBlocker[]; total?: number } | undefined;
  if (!d || !Array.isArray(d.blockers) || d.blockers.length === 0) return null;
  return { blockers: d.blockers, total: d.total ?? d.blockers.length };
}

export const assetKeys = {
  all: ["assets"] as const,
  kind: (kind: AssetKind) => ["assets", kind] as const,
};

export function useAssets(kind: AssetKind) {
  return useQuery({
    queryKey: assetKeys.kind(kind),
    queryFn: ({ signal }) => http.get<Asset[]>(fpath(`/assets?kind=${kind}`), signal),
    refetchInterval: 8000,
  });
}

export function syncAssets(kind: AssetKind) {
  return http.post<{ ok: string }>(fpath(`/assets/sync?kind=${kind}`));
}

function useAssetMutation<TData, TVars>(mutationFn: (vars: TVars) => Promise<TData>) {
  const qc = useQueryClient();
  return useMutation({
    mutationFn,
    onSuccess: async () => {
      await qc.invalidateQueries({ queryKey: assetKeys.all });
      await qc.invalidateQueries({ queryKey: fsKeys.all });
      await qc.invalidateQueries({ queryKey: ["asset-content"] });
    },
  });
}

export function useCreateAsset() {
  return useAssetMutation((input: CreateAssetInput) => http.post<Asset>(fpath("/assets"), input));
}

export function useCopyAsset() {
  return useAssetMutation((input: { id: string; name: string }) =>
    http.post<Asset>(fpath(`/assets/${input.id}/copy`), { name: input.name }),
  );
}

export function useRenameAsset() {
  return useAssetMutation((input: { id: string; expected: number; name: string }) =>
    http.post<Asset>(fpath(`/assets/${input.id}/rename`), { expected: input.expected, name: input.name }),
  );
}

export function useSetAssetDeps() {
  return useAssetMutation((input: { id: string; expected: number; deps: AssetDep[] }) =>
    http.post<Asset>(fpath(`/assets/${input.id}/deps`), { expected: input.expected, deps: input.deps }),
  );
}

export function useUpdateAssetContent() {
  return useAssetMutation((input: { id: string; expected: number; content: string }) =>
    http.post<Asset>(fpath(`/assets/${input.id}/content`), { expected: input.expected, content: input.content }),
  );
}

export function useSetAssetWeldKind() {
  return useAssetMutation((input: { id: string; expected: number; weldKind: string }) =>
    http.post<Asset>(fpath(`/assets/${input.id}/weld-kind`), { expected: input.expected, weldKind: input.weldKind }),
  );
}

export function usePublishAsset() {
  return useAssetMutation((input: { id: string; expected: number }) =>
    http.post<Asset>(fpath(`/assets/${input.id}/publish`), { expected: input.expected }),
  );
}

export function useDisableAsset() {
  return useAssetMutation((input: { id: string; expected: number }) =>
    http.post<Asset>(fpath(`/assets/${input.id}/disable`), { expected: input.expected }),
  );
}

export function useEnableAsset() {
  return useAssetMutation((input: { id: string; expected: number }) =>
    http.post<Asset>(fpath(`/assets/${input.id}/enable`), { expected: input.expected }),
  );
}

// 删除也带当前修订，别人刚改过回冲突，提示刷新后再删。
export function useDeleteAsset() {
  return useAssetMutation((input: { id: string; expected: number }) =>
    http.post(fpath(`/assets/${input.id}/delete`), { expected: input.expected }),
  );
}

// 升档：复制一份到所选厂级文件夹，落成草稿；每次都另起一份。
export function usePromoteAsset() {
  return useAssetMutation((input: { id: string; folderId?: string }) => http.post<Asset>(fpath(`/assets/${input.id}/promote`), { folderId: input.folderId ?? "" }));
}

// useAssetContent 读正文。fresh 给编辑弹窗：单独缓存、不当新鲜，每次打开都重取，不沿用详情面板正在取的那次。
export function useAssetContent(id: string | null, opts?: { fresh?: boolean }) {
  const fresh = opts?.fresh ?? false;
  return useQuery({
    queryKey: fresh ? ["asset-content", id, "edit"] : ["asset-content", id],
    queryFn: ({ signal }) => http.get<{ content: string }>(fpath(`/assets/${id}/content`), signal),
    enabled: Boolean(id),
    ...(fresh ? { staleTime: 0 } : {}),
  });
}
