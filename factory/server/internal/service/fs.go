package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"wmesh/factory/internal/platform/audit"
	"wmesh/factory/internal/platform/domain"
	"wmesh/factory/internal/platform/secret"
	"wmesh/factory/internal/store"
)

// FSNodeView 是目录节点加可选资产元数据，不含正文。
type FSNodeView struct {
	store.FSNode            // 嵌入的目录节点，不含正文
	OwnerName    string     `json:"ownerName,omitempty"` // 个人树主人显示名
	Asset        *AssetView `json:"asset,omitempty"`     // 文件才有；不含正文
}

// ChannelFSNode 是经通道给云端看的目录行，只留结构和文件元数据，不带人员。
type ChannelFSNode struct {
	ID        uuid.UUID        `json:"id"`                // 目录节点身份
	Name      string           `json:"name"`              // 显示名；根节点为空
	ParentID  *uuid.UUID       `json:"parentId"`          // 父文件夹；空表示根
	NodeKind  string           `json:"nodeKind"`          // folder 或 file
	AssetKind string           `json:"assetKind"`         // process 或 project
	TreeLevel string           `json:"treeLevel"`         // platform / factory / personal
	AssetID   *uuid.UUID       `json:"assetId,omitempty"` // 文件才有的资产身份
	Asset     *PromotableAsset `json:"asset,omitempty"`   // 文件才有；不含正文和创建人
}

// ListFS 列出当前人能看见的目录；同事看不到别人的个人树。
func (s *Assets) ListFS(ctx context.Context, token, kind string) ([]FSNodeView, error) {
	// 核对登录仍有效，后面的操作都靠这次会话。
	acc, err := s.RequireActive(ctx, token)
	// 登录已失效则拒绝，避免未登录的人继续。
	if err != nil {
		return nil, err
	}
	// 目录只分工艺和工程，别的种类拒绝。
	if kind != KindProcess && kind != KindProject {
		return nil, domain.ErrNotFound
	}
	// 这一步失败则停下，避免带着残缺结果继续。
	if err := s.ensureVisibleRoots(ctx, acc, kind); err != nil {
		return nil, err
	}
	// 读出该种类的全部目录节点。
	nodes, err := s.store.ListFSNodes(ctx, kind)
	// 目录读失败则列表不返回。
	if err != nil {
		return nil, err
	}
	// 超管能看见别人的个人树；示教器上不给，超管看全部个人件只在网页（口径 K2）。
	admin := s.isComputerAdmin(ctx, acc) && !s.isAppSession(ctx, token)
	// 先按节点数准备可见列表，再按人筛。
	visible := make([]FSNode, 0, len(nodes))
	// 同事看不到别人的个人树，看不见的丢掉。
	for _, n := range nodes {
		// 别人的个人树看不见，这一条丢掉。
		if !canSeeFSNode(acc.ID, admin, n) {
			continue
		}
		// 当前人能看见的节点放进结果。
		visible = append(visible, n)
	}
	// 补上各文件节点的资产信息。
	views, err := s.decorateFS(ctx, visible)
	// 补不上就停。
	if err != nil {
		return nil, err
	}
	// 网页会话原样交回；示教器只认识焊接参数和包角，自建种类的工艺节点不给它。
	if !s.isAppSession(ctx, token) {
		return views, nil
	}
	// 按数量先准备容器。
	out := make([]FSNodeView, 0, len(views))
	// 逐个节点筛掉示教器不认识的工艺。
	for _, v := range views {
		// 这个节点挂的是示教器不认识的种类就跳过。
		if v.Asset != nil && padHidesProcess(v.Asset.Kind, v.Asset.TemplateID) {
			continue
		}
		// 其余照给。
		out = append(out, v)
	}
	return out, nil
}

// ListFSForChannel 给云端看本厂全部目录结构，不含正文，也不带主人和创建人。
func (s *Assets) ListFSForChannel(ctx context.Context, kind string) ([]ChannelFSNode, error) {
	// 通道只认工艺或工程目录，别的种类拒绝。
	if kind != "" && kind != KindProcess && kind != KindProject {
		return nil, domain.ErrNotFound
	}
	// 没指定种类时按工艺目录给云端看。
	if kind == "" {
		// 没指定种类时通道按工艺目录看。
		kind = KindProcess
	}
	// 根建不出来则目录列表失败。
	if _, err := s.store.EnsureFSRoot(ctx, kind, store.FSTreePlatform, nil); err != nil {
		return nil, err
	}
	// 根建不出来则目录列表失败。
	if _, err := s.store.EnsureFSRoot(ctx, kind, store.FSTreeFactory, nil); err != nil {
		return nil, err
	}
	// 读出该种类的全部目录节点。
	nodes, err := s.store.ListFSNodes(ctx, kind)
	// 目录读失败则列表不返回。
	if err != nil {
		return nil, err
	}
	// 只交结构和文件元数据，人员名册不出厂；只读查询成功不记允许。
	return s.channelFS(ctx, nodes), nil
}

// channelFS 把目录节点抄成通道行：不查人员表，主人和创建人都不带。
func (s *Assets) channelFS(ctx context.Context, nodes []FSNode) []ChannelFSNode {
	// 按节点数准备通道行，空目录也回空数组。
	out := make([]ChannelFSNode, 0, len(nodes))
	// 逐个节点抄结构，文件再补资产元数据。
	for _, n := range nodes {
		// 只抄白名单里的结构字段，个人树主人不抄。
		row := ChannelFSNode{
			ID: n.ID, Name: n.Name, ParentID: n.ParentID, NodeKind: n.NodeKind,
			AssetKind: n.AssetKind, TreeLevel: n.TreeLevel, AssetID: n.AssetID,
		}
		// 文件节点才补资产元数据，文件夹不用。
		if n.AssetID != nil {
			// 元数据读得到才挂上，读不到就只留目录节点。
			if a, err := s.loadAnyMeta(ctx, *n.AssetID); err == nil {
				// 只留升档要看的元数据，正文和创建人都不带。
				p := toPromotable(a)
				// 文件节点挂上精简后的元数据。
				row.Asset = &p
			}
		}
		// 抄好的一行放进结果。
		out = append(out, row)
	}
	return out
}

// ApplyPlatformFSLayout 通道对齐云端平台目录；只动已到达的副本。
func (s *Assets) ApplyPlatformFSLayout(ctx context.Context, layout store.PlatformFSLayout) error {
	// 布局对齐失败则记拒绝。
	if err := s.store.ApplyPlatformFSLayout(ctx, layout); err != nil {
		// 目录对齐失败时记拒绝，布局保持原样。
		_ = s.audit(ctx, nil, nil, "apply_fs", layout.Kind, audit.Deny)
		return err
	}
	// 对齐成功要记审计，没记上则不算对齐完。
	return s.audit(ctx, nil, nil, "apply_fs", layout.Kind, audit.Allow)
}

// CreateFSFolder 在可写树里新建文件夹；平台级副本树只读。
func (s *Assets) CreateFSFolder(ctx context.Context, token string, parentID uuid.UUID, name string) (FSNode, error) {
	// 核对登录仍有效，后面的操作都靠这次会话。
	acc, err := s.RequireActive(ctx, token)
	// 登录已失效则拒绝，避免未登录的人继续。
	if err != nil {
		return FSNode{}, err
	}
	// 读出目录节点，没有则不能改。
	parent, err := s.store.FSNodeByID(ctx, parentID)
	// 节点读不到则记拒绝。
	if err != nil {
		// 建文件夹被拒时补记审计，写失败仍不建。
		_ = s.audit(ctx, &acc.ID, nil, "create_fs_folder", name, audit.Deny)
		return FSNode{}, err
	}
	// 只能在文件夹下新建，文件下面拒绝。
	if parent.NodeKind != store.FSNodeFolder {
		// 建文件夹被拒时补记审计，写失败仍不建。
		_ = s.audit(ctx, &acc.ID, nil, "create_fs_folder", name, audit.Deny)
		return FSNode{}, domain.ErrForbidden
	}
	// 这棵树只读或不是主人则记拒绝；示教器上不能动别人的个人树。
	if err := s.canWriteFSAs(ctx, token, acc, parent); err != nil {
		// 建文件夹被拒时补记审计，写失败仍不建。
		_ = s.audit(ctx, &acc.ID, nil, "create_fs_folder", name, audit.Deny)
		return FSNode{}, err
	}
	// 在可写的父文件夹下新建文件夹。
	row, err := s.store.InsertFSFolder(ctx, parentID, name)
	// 新建失败则记拒绝。
	if err != nil {
		// 建文件夹被拒时补记审计，写失败仍不建。
		_ = s.audit(ctx, &acc.ID, nil, "create_fs_folder", name, audit.Deny)
		return FSNode{}, err
	}
	// 成功必须记上审计，没记上则本次不算做成。
	if err := s.audit(ctx, &acc.ID, nil, "create_fs_folder", row.ID.String(), audit.Allow); err != nil {
		return FSNode{}, err
	}
	return row, nil
}

// RenameFSNode 改文件夹名；文件改名走资产改名。
func (s *Assets) RenameFSNode(ctx context.Context, token string, nodeID uuid.UUID, name string) (FSNode, error) {
	// 核对登录仍有效，后面的操作都靠这次会话。
	acc, err := s.RequireActive(ctx, token)
	// 登录已失效则拒绝，避免未登录的人继续。
	if err != nil {
		return FSNode{}, err
	}
	// 读出目录节点，没有则不能改。
	n, err := s.store.FSNodeByID(ctx, nodeID)
	// 节点读不到则记拒绝。
	if err != nil {
		// 改名被拒时补记审计，写失败仍不改。
		_ = s.audit(ctx, &acc.ID, nil, "rename_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 文件改名走资产，目录这里只改文件夹。
	if n.NodeKind != store.FSNodeFolder {
		// 改名被拒时补记审计，写失败仍不改。
		_ = s.audit(ctx, &acc.ID, nil, "rename_fs", nodeID.String(), audit.Deny)
		return FSNode{}, domain.ErrForbidden
	}
	// 这棵树只读或不是主人则记拒绝；示教器上不能动别人的个人树。
	if err := s.canWriteFSAs(ctx, token, acc, n); err != nil {
		// 改名被拒时补记审计，写失败仍不改。
		_ = s.audit(ctx, &acc.ID, nil, "rename_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 只改文件夹的名字，文件改名走资产。
	row, err := s.store.RenameFSNode(ctx, nodeID, name)
	// 改名失败则记拒绝。
	if err != nil {
		// 改名被拒时补记审计，写失败仍不改。
		_ = s.audit(ctx, &acc.ID, nil, "rename_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 成功必须记上审计，没记上则本次不算做成。
	if err := s.audit(ctx, &acc.ID, nil, "rename_fs", nodeID.String(), audit.Allow); err != nil {
		return FSNode{}, err
	}
	return row, nil
}

// MoveFSNode 把节点挂到同一棵树的另一个文件夹。
func (s *Assets) MoveFSNode(ctx context.Context, token string, nodeID, parentID uuid.UUID) (FSNode, error) {
	// 核对登录仍有效，后面的操作都靠这次会话。
	acc, err := s.RequireActive(ctx, token)
	// 登录已失效则拒绝，避免未登录的人继续。
	if err != nil {
		return FSNode{}, err
	}
	// 读出目录节点，没有则不能改。
	n, err := s.store.FSNodeByID(ctx, nodeID)
	// 节点读不到则记拒绝。
	if err != nil {
		// 移动被拒时补记审计，位置保持不变。
		_ = s.audit(ctx, &acc.ID, nil, "move_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 读出目录节点，没有则不能改。
	parent, err := s.store.FSNodeByID(ctx, parentID)
	// 节点读不到则记拒绝。
	if err != nil {
		// 移动被拒时补记审计，位置保持不变。
		_ = s.audit(ctx, &acc.ID, nil, "move_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 这棵树只读或不是主人则记拒绝；示教器上不能动别人的个人树。
	if err := s.canWriteFSAs(ctx, token, acc, n); err != nil {
		// 移动被拒时补记审计，位置保持不变。
		_ = s.audit(ctx, &acc.ID, nil, "move_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 这棵树只读或不是主人则记拒绝；示教器上不能动别人的个人树。
	if err := s.canWriteFSAs(ctx, token, acc, parent); err != nil {
		// 移动被拒时补记审计，位置保持不变。
		_ = s.audit(ctx, &acc.ID, nil, "move_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 把节点挂到同一棵树的另一个文件夹。
	row, err := s.store.MoveFSNode(ctx, nodeID, parentID)
	// 移动失败则记拒绝，位置不变。
	if err != nil {
		// 移动被拒时补记审计，位置保持不变。
		_ = s.audit(ctx, &acc.ID, nil, "move_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 成功必须记上审计，没记上则本次不算做成。
	if err := s.audit(ctx, &acc.ID, nil, "move_fs", nodeID.String(), audit.Allow); err != nil {
		return FSNode{}, err
	}
	return row, nil
}

// MoveAssetInto 把已有资产的文件节点挂到指定文件夹。
func (s *Assets) MoveAssetInto(ctx context.Context, token string, assetID, parentID uuid.UUID) (FSNode, error) {
	// 按资产找到它的文件节点。
	file, err := s.store.FSFileByAsset(ctx, assetID)
	// 失败则记拒绝并停下，不继续往下改。
	if err != nil {
		// 核对登录仍有效，后面的操作都靠这次会话。
		acc, accErr := s.RequireActive(ctx, token)
		// 会话还在才补记拒绝，未登录就只返回错误。
		if accErr == nil {
			// 移动被拒时补记审计，位置保持不变。
			_ = s.audit(ctx, &acc.ID, nil, "move_fs", assetID.String(), audit.Deny)
		}
		return FSNode{}, err
	}
	// 把节点挂到同一棵树的另一个文件夹。
	return s.MoveFSNode(ctx, token, file.ID, parentID)
}

// CopyFSNode 把文件夹或文件复制到可写目录；原件不动。
func (s *Assets) CopyFSNode(ctx context.Context, token string, nodeID, destID uuid.UUID) (FSNode, error) {
	// 核对登录仍有效，后面的操作都靠这次会话。
	acc, err := s.RequireActive(ctx, token)
	// 登录已失效则拒绝，避免未登录的人继续。
	if err != nil {
		return FSNode{}, err
	}
	// 读出目录节点，没有则不能改。
	src, err := s.store.FSNodeByID(ctx, nodeID)
	// 节点读不到则记拒绝。
	if err != nil {
		// 复制被拒时补记审计，原件保持不动。
		_ = s.audit(ctx, &acc.ID, nil, "copy_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 读出目录节点，没有则不能改。
	dest, err := s.store.FSNodeByID(ctx, destID)
	// 节点读不到则记拒绝。
	if err != nil {
		// 复制被拒时补记审计，原件保持不动。
		_ = s.audit(ctx, &acc.ID, nil, "copy_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 这棵树只读或不是主人则记拒绝；示教器上不能动别人的个人树。
	if err := s.canWriteFSAs(ctx, token, acc, dest); err != nil {
		// 复制被拒时补记审计，原件保持不动。
		_ = s.audit(ctx, &acc.ID, nil, "copy_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 不能粘到这里则记拒绝，原件保持不动。
	if err := canCopyFSInto(acc.ID, src, dest); err != nil {
		// 复制被拒时补记审计，原件保持不动。
		_ = s.audit(ctx, &acc.ID, nil, "copy_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 沿完整父链查目标是不是在源里面，层级再深也不放行。
	inside, err := s.store.FSIsWithin(ctx, dest.ID, src.ID)
	// 父链查不清就记拒绝，库错误不能当成不在里面。
	if err != nil {
		// 复制被拒时补记审计，原件保持不动。
		_ = s.audit(ctx, &acc.ID, nil, "copy_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 目标在源里面会成环，拒绝粘贴。
	if inside {
		// 复制被拒时补记审计，原件保持不动。
		_ = s.audit(ctx, &acc.ID, nil, "copy_fs", nodeID.String(), audit.Deny)
		return FSNode{}, domain.ErrCycle
	}
	// 先只读走一遍整棵子树，有一件不能复制就整体拒绝。
	if err := s.precheckFSCopy(ctx, acc, src); err != nil {
		// 复制被拒时补记审计，原件保持不动。
		_ = s.audit(ctx, &acc.ID, nil, "copy_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 递归复制到目标文件夹，原件不动。
	row, made, err := s.copyFSInto(ctx, token, src, dest)
	// 复制失败则删掉本次新建的顶层节点和连带复制出的工艺，再记拒绝。
	if err != nil {
		// 请求可能正是断开才失败的，回收不能跟着取消。
		rctx := context.WithoutCancel(ctx)
		// 已建出顶层文件夹才回收，尽量不留半截。
		if row.ID != uuid.Nil {
			// 回收失败也返回原来的错误，不盖住真因。
			_ = s.DeleteFSNode(rctx, token, row.ID)
		}
		// 工程连带复制的工艺在工艺树里，删文件夹带不走；工程删完才没人引用，所以排在后面。
		for _, id := range made {
			// 回收失败也返回原来的错误，不盖住真因。
			_ = s.DeleteAsset(rctx, token, id)
		}
		// 复制被拒时补记审计，原件保持不动。
		_ = s.audit(ctx, &acc.ID, nil, "copy_fs", nodeID.String(), audit.Deny)
		return FSNode{}, err
	}
	// 成功必须记上审计，没记上则本次不算做成。
	if err := s.audit(ctx, &acc.ID, nil, "copy_fs", row.ID.String(), audit.Allow); err != nil {
		return FSNode{}, err
	}
	return row, nil
}

// precheckFSCopy 只读走一遍子树，每个文件按另存工艺的口径核，不建任何东西。
func (s *Assets) precheckFSCopy(ctx context.Context, acc Account, n FSNode) error {
	// 文件夹本身不用核，逐个看下级。
	if n.NodeKind == store.FSNodeFolder {
		// 读出下级，准备逐个核对。
		kids, err := s.store.ListFSChildren(ctx, n.ID)
		// 下级读失败则不敢放行，整体拒绝。
		if err != nil {
			return err
		}
		// 下级逐个往下核，一个不过就整体拒绝。
		for _, k := range kids {
			// 这一支有不能复制的就停，什么都不建。
			if err := s.precheckFSCopy(ctx, acc, k); err != nil {
				return err
			}
		}
		return nil
	}
	// 文件节点没有资产则无法复制。
	if n.AssetID == nil {
		return domain.ErrNotFound
	}
	// 只读元数据核状态，正文留到真复制时再验摘要。
	a, err := s.loadAnyMeta(ctx, *n.AssetID)
	// 资产读不到则整体拒绝。
	if err != nil {
		return err
	}
	// 工程按复制工程的口径核。
	if a.Kind == KindProject {
		// 和单件复制工程同一口径。
		return s.canCopyProject(ctx, acc, a)
	}
	// 和单件另存同一口径，免得两边松紧不一。
	return s.canCopyProcess(ctx, acc, a)
}

// copyFSInto 递归复制到目标文件夹；出错时返回已建出的文件夹，由调用方回收。
// 另交回工程连带复制出的工艺身份，成败都交，调用方失败时好一并删掉。
func (s *Assets) copyFSInto(ctx context.Context, token string, src, dest FSNode) (FSNode, []uuid.UUID, error) {
	// 起名先用节点名，文件夹没有别的名字。
	wanted := src.Name
	// 文件的节点名撞名时会带编号或停在旧名，只当目录里的唯一键，起名用资产名。
	if src.NodeKind == store.FSNodeFile && src.AssetID != nil {
		// 读出资产取它现在的名字。
		a, err := s.loadAnyMeta(ctx, *src.AssetID)
		// 资产读不到就停，后面也复制不了。
		if err != nil {
			return FSNode{}, nil, err
		}
		// 换成资产名去避重。
		wanted = a.Name
	}
	// 目标下不撞名，占用了就加副本字样。
	name, err := s.uniqueFSName(ctx, dest.ID, wanted)
	// 起名失败则这次复制停下。
	if err != nil {
		return FSNode{}, nil, err
	}
	// 文件夹先建同名目录，再递归复制下级。
	if src.NodeKind == store.FSNodeFolder {
		// 在目标下建同名文件夹，再递归装下级。
		folder, err := s.CreateFSFolder(ctx, token, dest.ID, name)
		// 文件夹建失败则这次复制停下。
		if err != nil {
			return FSNode{}, nil, err
		}
		// 读出下级，准备递归复制或删除。
		kids, err := s.store.ListFSChildren(ctx, src.ID)
		// 下级读失败则交回已建的文件夹，好让调用方删掉。
		if err != nil {
			return folder, nil, err
		}
		// 攒下各级连带复制出的工艺。
		made := []uuid.UUID{}
		// 文件夹的下级继续复制，一个失败就停下。
		for _, k := range kids {
			// 这一支接着往下复制，工艺身份另外收着。
			_, more, err := s.copyFSInto(ctx, token, k, folder)
			// 失败的那一支也可能已建出工艺，先并进来。
			made = append(made, more...)
			// 下级失败则交回这层文件夹，连同已复制的一起回收。
			if err != nil {
				return folder, made, err
			}
		}
		return folder, made, nil
	}
	// 文件节点没有资产则无法复制。
	if src.AssetID == nil {
		return FSNode{}, nil, domain.ErrNotFound
	}
	// 文件按种类另存（工程连带复制普通工艺），再挂到目标目录。
	copied, made, err := s.copyAsset(ctx, token, *src.AssetID, name)
	// 复制失败则目录复制停下。
	if err != nil {
		return FSNode{}, nil, err
	}
	// 按资产找到它的文件节点。
	file, err := s.store.FSFileByAsset(ctx, copied.ID)
	// 文件节点找不到则删掉刚建的副本，再停下。
	if err != nil {
		// 副本可能不在目标下，这里自己回收，失败不盖住真因。
		_ = s.DeleteAsset(context.WithoutCancel(ctx), token, copied.ID)
		return FSNode{}, made, err
	}
	// 新文件已经在目标下就不用再搬。
	if file.ParentID != nil && *file.ParentID == dest.ID {
		return file, made, nil
	}
	// 新文件若没落在目标下，再挂过去。
	moved, err := s.MoveAssetInto(ctx, token, copied.ID, dest.ID)
	// 挂不过去则删掉留在别处的副本，免得多出一份。
	if err != nil {
		// 回收失败也返回原来的错误，不盖住真因。
		_ = s.DeleteAsset(context.WithoutCancel(ctx), token, copied.ID)
		return FSNode{}, made, err
	}
	return moved, made, nil
}

// uniqueFSName 目标文件夹下不撞名；已占用则加「副本」，原名过长先截短再接。
func (s *Assets) uniqueFSName(ctx context.Context, parentID uuid.UUID, wanted string) (string, error) {
	// 去掉两端空白，空的改成未命名。
	wanted = strings.TrimSpace(wanted)
	// 空名字不能建节点，先改成未命名。
	if wanted == "" {
		// 空名字不能建节点，改成未命名再避开重名。
		wanted = "未命名"
	}
	// 读出下级，准备递归复制或删除。
	kids, err := s.store.ListFSChildren(ctx, parentID)
	// 下级读失败则停在这里，不继续递归。
	if err != nil {
		return "", err
	}
	// 记下目标文件夹里已有的名字。
	taken := make(map[string]struct{}, len(kids))
	// 记下已占用的名字，后面避开它们。
	for _, k := range kids {
		// 这个名字已被占用，候选要避开。
		taken[k.Name] = struct{}{}
	}
	// 先试原名，再试带副本字样的尾巴。
	tails := []string{"", " - 副本"}
	// 名字被占就加序号，最多试到九十九。
	for i := 2; i <= 99; i++ {
		// 原名和一次副本都被占时，继续加序号。
		tails = append(tails, fmt.Sprintf(" - 副本 (%d)", i))
	}
	// 挑一个不撞名的候选，过长的先截短再用。
	for _, tail := range tails {
		// 原名过长就先截短再接尾巴，不再整条丢掉。
		c := clipFSName(wanted, tail)
		// 这个名字还没被占用，就用它。
		if _, ok := taken[c]; !ok {
			return c, nil
		}
	}
	// 一百个候选真的都被占了，才按同名拒绝。
	return "", domain.ErrDuplicateName
}

// clipFSName 原名按字截短再接上尾巴，整体不超过目录名上限。
func clipFSName(name, tail string) string {
	// 尾巴要完整保留，先算原名还能留几个字。
	keep := store.FSNameMax - utf8.RuneCountInString(tail)
	// 按字切开，免得把一个汉字切成半截。
	r := []rune(name)
	// 超出可留字数才截，没超就原样用。
	if keep >= 0 && len(r) > keep {
		// 截到可留字数，并去掉截口处的空白。
		name = strings.TrimSpace(string(r[:keep]))
	}
	return name + tail
}

// canCopyFSInto 工艺树和工程树各贴各的、个人树只许主人贴：同树可粘贴；平台副本可粘进本厂厂级。
func canCopyFSInto(personID uuid.UUID, src, dest FSNode) error {
	// 只能粘进文件夹，根节点本身不能当源。
	if dest.NodeKind != store.FSNodeFolder || src.ParentID == nil {
		return domain.ErrForbidden
	}
	// 副本总建在当前人名下，别人的个人树贴不进去，先拒免得留草稿。
	if dest.TreeLevel == store.FSTreePersonal && (dest.OwnerID == nil || *dest.OwnerID != personID) {
		return domain.ErrForbidden
	}
	// 工艺和工程不能贴到对方的树上。
	if dest.AssetKind != src.AssetKind {
		return domain.ErrForbidden
	}
	// 同一棵树可以直接粘贴。
	if sameFSTree(src, dest) {
		return nil
	}
	// 平台副本可以粘进本厂厂级，其它跨树拒绝。
	if src.TreeLevel == store.FSTreePlatform && dest.TreeLevel == store.FSTreeFactory {
		return nil
	}
	return domain.ErrForbidden
}

// sameFSTree 同一棵树：级别相同、个人树还要同一主人。
func sameFSTree(a, b FSNode) bool {
	// 同一棵个人树还要主人相同。
	return a.TreeLevel == b.TreeLevel && ownerEqPtr(a.OwnerID, b.OwnerID)
}

// ownerEqPtr 比较可选主人身份。
func ownerEqPtr(a, b *uuid.UUID) bool {
	// 两边都没有主人，算同一棵非个人树。
	if a == nil && b == nil {
		return true
	}
	// 只有一边有主人则不是同一棵树。
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// DeleteFSNode 删文件夹（先整体预检再递归）或本厂原件文件；平台级副本不能从目录删。
func (s *Assets) DeleteFSNode(ctx context.Context, token string, nodeID uuid.UUID) error {
	// 不带期望修订，示教器和内部回收走这里
	return s.DeleteFSNodeAt(ctx, token, nodeID, 0)
}

// DeleteFSNodeAt 同 DeleteFSNode；删的是文件且带了期望修订（大于零）时，修订对不上回冲突，原件不变。
// 文件夹不看期望修订。
func (s *Assets) DeleteFSNodeAt(ctx context.Context, token string, nodeID uuid.UUID, expected int64) error {
	// 核对登录仍有效，后面的操作都靠这次会话。
	acc, err := s.RequireActive(ctx, token)
	// 登录已失效则拒绝，避免未登录的人继续。
	if err != nil {
		return err
	}
	// 读出目录节点，没有则不能改。
	n, err := s.store.FSNodeByID(ctx, nodeID)
	// 节点读不到则记拒绝。
	if err != nil {
		// 删除被拒时补记审计，节点先留着。
		_ = s.audit(ctx, &acc.ID, nil, "delete_fs", nodeID.String(), audit.Deny)
		return err
	}
	// 根节点不能从目录里删掉。
	if n.ParentID == nil {
		// 删除被拒时补记审计，节点先留着。
		_ = s.audit(ctx, &acc.ID, nil, "delete_fs", nodeID.String(), audit.Deny)
		return domain.ErrForbidden
	}
	// 平台副本不能从厂端目录删。
	if n.TreeLevel == store.FSTreePlatform {
		// 删除被拒时补记审计，节点先留着。
		_ = s.audit(ctx, &acc.ID, nil, "delete_fs", nodeID.String(), audit.Deny)
		return domain.ErrForbidden
	}
	// 这棵树只读或不是主人则记拒绝；示教器上不能动别人的个人树。
	if err := s.canWriteFSAs(ctx, token, acc, n); err != nil {
		// 删除被拒时补记审计，节点先留着。
		_ = s.audit(ctx, &acc.ID, nil, "delete_fs", nodeID.String(), audit.Deny)
		return err
	}
	// 删文件夹先只读预检整棵子树，有一件删不了就一个都不删。
	if n.NodeKind != store.FSNodeFile {
		// 预检不过就拒绝，免得前面的工艺已被物理删掉。
		if err := s.checkFSDeletable(ctx, acc, nodeID); err != nil {
			// 删除被拒时补记审计，节点先留着。
			_ = s.audit(ctx, &acc.ID, nil, "delete_fs", nodeID.String(), audit.Deny)
			return err
		}
	}
	// 单删文件且带了期望修订，按修订删，别人刚改过的不删
	if n.NodeKind == store.FSNodeFile && expected > 0 && n.AssetID != nil {
		// 带上期望修订去删资产
		return s.deleteAsset(ctx, token, *n.AssetID, expected)
	}
	// 预检已过，按原顺序递归删掉这一支。
	return s.deleteFSTree(ctx, token, acc, n)
}

// checkFSDeletable 只读递归查文件夹下每个文件：缺资产、读不到、无权或仍被引用都算不过。
func (s *Assets) checkFSDeletable(ctx context.Context, acc Account, folderID uuid.UUID) error {
	// 读出直接下级，逐个往下查。
	kids, err := s.store.ListFSChildren(ctx, folderID)
	// 下级读失败则不敢放行，整体拒绝。
	if err != nil {
		return err
	}
	// 逐个下级预检，一个不过就整体拒绝。
	for _, k := range kids {
		// 子文件夹往下递归，里面的文件同样要查。
		if k.NodeKind != store.FSNodeFile {
			// 下层有一个不过就停，整体都不删。
			if err := s.checkFSDeletable(ctx, acc, k.ID); err != nil {
				return err
			}
			// 文件夹本身没有资产，查完下层就看下一个。
			continue
		}
		// 文件节点缺资产就算不过，和单删文件同一口径。
		if k.AssetID == nil {
			return domain.ErrNotFound
		}
		// 读本厂原件元数据，读不到就删不了。
		cur, err := s.loadCheckedMeta(ctx, *k.AssetID)
		// 元数据读不到则整体拒绝。
		if err != nil {
			return err
		}
		// 按级别核制作权，和单删资产同一口径。
		if err := s.canAuthorLevel(ctx, acc, cur.Level); err != nil {
			return err
		}
		// 个人级不是创建人也不是管理员则整体拒绝。
		if err := s.canTouchPersonal(ctx, acc, cur); err != nil {
			return err
		}
		// 查是否仍被工程钉着。
		used, err := s.store.AssetIsReferenced(ctx, *k.AssetID)
		// 引用关系查不清则先不删。
		if err != nil {
			return err
		}
		// 仍被工程钉着就整体拒绝。
		if used {
			return domain.ErrReferenced
		}
	}
	return nil
}

// deleteFSTree 递归删节点：文件走删资产，文件夹删空下级后删自己并记审计。
func (s *Assets) deleteFSTree(ctx context.Context, token string, acc Account, n FSNode) error {
	// 文件改走资产删除，仍被引用则拒绝。
	if n.NodeKind == store.FSNodeFile {
		// 文件节点没有资产则无法删除。
		if n.AssetID == nil {
			return domain.ErrNotFound
		}
		// 文件节点改走资产删除，仍被引用则拒绝。
		return s.DeleteAsset(ctx, token, *n.AssetID)
	}
	// 读出下级，准备逐个递归删除。
	kids, err := s.store.ListFSChildren(ctx, n.ID)
	// 下级读失败则停在这里，不继续递归。
	if err != nil {
		return err
	}
	// 先递归删下级，一个失败就停。
	for _, k := range kids {
		// 下级删失败则停，避免留下半截树。
		if err := s.deleteFSTree(ctx, token, acc, k); err != nil {
			return err
		}
	}
	// 失败则记拒绝并停下，不继续往下改。
	if err := s.store.DeleteFSNode(ctx, n.ID); err != nil {
		// 删除被拒时补记审计，节点先留着。
		_ = s.audit(ctx, &acc.ID, nil, "delete_fs", n.ID.String(), audit.Deny)
		return err
	}
	// 删掉之后记成功；审计失败则调用方当没删成。
	return s.audit(ctx, &acc.ID, nil, "delete_fs", n.ID.String(), audit.Allow)
}

// isComputerAdmin 工厂超管或整厂组织管理员，可看见别人的个人树。
func (s *kernel) isComputerAdmin(ctx context.Context, acc Account) bool {
	// 按本厂权限判断当前人能不能做。
	return s.can(ctx, acc, permManageAccount) == nil
}

// canSeeFSNode 平台/厂级人人可见；个人树仅主人或本厂管理员。
func canSeeFSNode(personID uuid.UUID, admin bool, n FSNode) bool {
	// 平台和厂级目录人人可见。
	if n.TreeLevel != store.FSTreePersonal {
		return true
	}
	// 个人树只给主人看，管理员在下面另判。
	if n.OwnerID != nil && *n.OwnerID == personID {
		return true
	}
	return admin
}

// canWriteFS 平台副本树只读；厂级本厂可写；个人树主人或本厂管理员可写。
func (s *kernel) canWriteFS(ctx context.Context, acc Account, n FSNode) error {
	// 平台树只读，厂级本厂可写，个人树看主人或管理员。
	switch n.TreeLevel {
	// 平台副本树只读，厂端不能改。
	case store.FSTreePlatform:
		return domain.ErrForbidden
	// 厂级目录本厂有效账号可以改。
	case store.FSTreeFactory:
		// 确认当前人能在该处制作厂级。
		return s.canAuthorFactory(ctx, acc)
	// 个人树只给主人或本厂管理员改。
	case store.FSTreePersonal:
		// 主人可以改自己的个人树。
		if n.OwnerID != nil && *n.OwnerID == acc.ID {
			return nil
		}
		// 按本厂权限判断当前人能不能做。
		return s.can(ctx, acc, permManageAccount)
	// 不认识的树一律拒绝写入。
	default:
		return domain.ErrForbidden
	}
}

// canWriteFSAs 在 canWriteFS 之上再看会话：示教器会话只能动自己的个人树，别人的一律拒，
// 超管改别人个人件只在网页（口径 K2）。
func (s *kernel) canWriteFSAs(ctx context.Context, token string, acc Account, n FSNode) error {
	// 示教器上碰别人的个人树直接拒
	if isForeignPersonal(acc.ID, n) && s.isAppSession(ctx, token) {
		return domain.ErrForbidden
	}
	// 其余照网页口径判
	return s.canWriteFS(ctx, acc, n)
}

// isForeignPersonal 是别人的个人树节点。
func isForeignPersonal(personID uuid.UUID, n FSNode) bool {
	// 个人树且主人不是自己才算
	return n.TreeLevel == store.FSTreePersonal && (n.OwnerID == nil || *n.OwnerID != personID)
}

// isAppSession 这张令牌是不是示教器会话；会话不在当不是，库读失败按示教器从严判，
// 免得库抖动时示教器上的超管看到、改到别人的个人树。
func (s *kernel) isAppSession(ctx context.Context, token string) bool {
	// 只拿令牌摘要对会话
	sess, err := s.store.SessionByTokenHash(ctx, secret.TokenHash(token))
	// 库读失败分不清种类，按示教器从严
	if err != nil {
		// 没有这条会话或已过期才当不是示教器
		return !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrSessionExpired)
	}
	// 种类是示教器才算
	return sess.Kind == store.SessionKindApp
}

// ensureVisibleRoots 保证平台、厂级和当前人的个人根存在。
func (s *Assets) ensureVisibleRoots(ctx context.Context, acc Account, kind string) error {
	// 根建不出来则目录列表失败。
	if _, err := s.store.EnsureFSRoot(ctx, kind, store.FSTreePlatform, nil); err != nil {
		return err
	}
	// 根建不出来则目录列表失败。
	if _, err := s.store.EnsureFSRoot(ctx, kind, store.FSTreeFactory, nil); err != nil {
		return err
	}
	// 个人根按当前人建，别人看不见。
	oid := acc.ID
	// 保证这棵根存在，没有就补上。
	_, err := s.store.EnsureFSRoot(ctx, kind, store.FSTreePersonal, &oid)
	return err
}

// decorateFS 补个人树主人名和文件资产元数据，不含正文。
func (s *Assets) decorateFS(ctx context.Context, nodes []FSNode) ([]FSNodeView, error) {
	// 先收集个人树主人，再一次把名字补上。
	ownerIDs := make([]uuid.UUID, 0, len(nodes))
	// 逐个节点补主人名和文件元数据。
	for _, n := range nodes {
		// 只有个人树带主人，有则去补名字。
		if n.OwnerID != nil {
			// 有主人的节点才去补名字。
			ownerIDs = append(ownerIDs, *n.OwnerID)
		}
	}
	// 补创建人或主人的名字，失败则列表不作数。
	people, err := s.store.PeopleByIDs(ctx, ownerIDs)
	// 名字补不上则整份列表失败。
	if err != nil {
		return nil, err
	}
	// 按节点数准备带名字的目录行。
	out := make([]FSNodeView, 0, len(nodes))
	// 逐个节点补主人名和文件元数据。
	for _, n := range nodes {
		// 先套上目录节点，名字和资产有则再补。
		view := FSNodeView{FSNode: n}
		// 只有个人树带主人，有则去补名字。
		if n.OwnerID != nil {
			// 查到主人就补显示名，没有就留空。
			if p, ok := people[*n.OwnerID]; ok {
				// 个人树显示主人的名字。
				view.OwnerName = p.DisplayName
				// 没有显示名就改用登录名，避免空白。
				if view.OwnerName == "" {
					// 没有显示名就用登录名，避免空白。
					view.OwnerName = p.LoginName
				}
			}
		}
		// 文件节点才去补资产元数据，文件夹不用。
		if n.AssetID != nil {
			// 元数据读得到才挂上，读不到就只留目录节点。
			if a, err := s.loadAnyMeta(ctx, *n.AssetID); err == nil {
				// 去掉正文再返回，避免工艺参数外泄。
				stripped := stripContent(a)
				// 给每行补上创建人名字，仍不含正文。
				views, err := s.decorateAssets(ctx, []Asset{stripped})
				// 只在恰好补到一行名字时挂上，失败就留空。
				if err == nil && len(views) == 1 {
					// 抄出一份再挂上，避免和列表共用底层。
					cp := views[0]
					// 文件节点带上资产元数据，不含正文。
					view.Asset = &cp
				}
			}
		}
		// 名字补完的一行放进列表。
		out = append(out, view)
	}
	return out, nil
}

// assetFolder 取资产文件所在的文件夹；查不到就给空身份，由调用方挂到树根。
func (s *Assets) assetFolder(ctx context.Context, assetID uuid.UUID) uuid.UUID {
	// 按资产找到它的文件节点。
	file, err := s.store.FSFileByAsset(ctx, assetID)
	// 没有文件节点或查失败都挂根，位置不影响资产能不能用。
	if err != nil || file.ParentID == nil {
		return uuid.Nil
	}
	return *file.ParentID
}

// placeCopyBeside 把副本文件放到源文件同一文件夹；失败不影响已建成的资产。
func (s *Assets) placeCopyBeside(ctx context.Context, srcID, newID uuid.UUID) {
	// 按资产找到它的文件节点。
	src, err := s.store.FSFileByAsset(ctx, srcID)
	// 旁边摆不上就停，不影响已经建成的资产。
	if err != nil || src.ParentID == nil {
		return
	}
	// 按资产找到它的文件节点。
	file, err := s.store.FSFileByAsset(ctx, newID)
	// 旁边摆不上就停，不影响已经建成的资产。
	if err != nil {
		return
	}
	// 不在同一棵树就不动位置，避免把个人文件搬到厂级。
	if src.TreeLevel != file.TreeLevel {
		return
	}
	// 把节点挂到同一棵树的另一个文件夹。
	_, _ = s.store.MoveFSNode(ctx, file.ID, *src.ParentID)
}

// assetPlace 是新建资产要挂的目录位置，和建资产同一事务落定。
type assetPlace struct {
	ParentID uuid.UUID // 目标文件夹；空则挂对应树根
	OrRoot   bool      // 挂不上就退回树根，给示教器和工程连带复制的工艺
}

// checkNewAssetFolder 网页新建先核目标文件夹：读不到或不可写就整笔拒绝。
func (s *Assets) checkNewAssetFolder(ctx context.Context, acc Account, parentID uuid.UUID) error {
	// 没指定父级就挂树根，不用再核。
	if parentID == uuid.Nil {
		return nil
	}
	// 读出目标文件夹，没有就不建资产。
	parent, err := s.store.FSNodeByID(ctx, parentID)
	// 目录不在或读失败就拒绝，资产一条都不落。
	if err != nil {
		return err
	}
	// 这棵树只读或不是主人则拒绝；种类和树在事务里再核。
	return s.canWriteFS(ctx, acc, parent)
}

// FolderLevel 交出文件夹所在树对应的资产级别；平台树只读，不能在里面建。
func (s *Assets) FolderLevel(ctx context.Context, token string, folderID uuid.UUID) (string, error) {
	// 核对登录仍有效，后面的操作都靠这次会话。
	if _, err := s.RequireActive(ctx, token); err != nil {
		return "", err
	}
	// 读出目标文件夹，没有就不建资产。
	n, err := s.store.FSNodeByID(ctx, folderID)
	// 目录不在或读失败就拒绝。
	if err != nil {
		return "", err
	}
	// 按树定级别。
	switch n.TreeLevel {
	// 厂级树建厂级。
	case store.FSTreeFactory:
		return AssetLevelFactory, nil
	// 个人树建个人级。
	case store.FSTreePersonal:
		return AssetLevelPersonal, nil
	// 平台树只读。
	default:
		return "", domain.ErrForbidden
	}
}

// padNewAssetFolder 示教器新建：目录不在或不可写就改挂树根，只有库错误才报错。
func (s *Assets) padNewAssetFolder(ctx context.Context, acc Account, parentID uuid.UUID) (uuid.UUID, error) {
	// 没指定父级就挂树根，不用再核。
	if parentID == uuid.Nil {
		return uuid.Nil, nil
	}
	// 读出目标文件夹，已删就改挂树根。
	parent, err := s.store.FSNodeByID(ctx, parentID)
	// 目录已经不在，退回树根，免得示教器一直重传。
	if errors.Is(err, domain.ErrNotFound) {
		return uuid.Nil, nil
	}
	// 库错误照实交回，这次新建不算成。
	if err != nil {
		return uuid.Nil, err
	}
	// 示教器上别人的个人树不往里放，改挂自己的树根（口径 K2）
	if isForeignPersonal(acc.ID, parent) {
		return uuid.Nil, nil
	}
	// 核当前人能不能往这里写，结果留给下面分辨。
	err = s.canWriteFS(ctx, acc, parent)
	// 没有写权限就退回树根，资产照样建成。
	if errors.Is(err, domain.ErrForbidden) {
		return uuid.Nil, nil
	}
	// 权限查询出错照实交回，不当成没权限。
	if err != nil {
		return uuid.Nil, err
	}
	return parentID, nil
}
