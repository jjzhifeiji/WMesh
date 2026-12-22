package service

import (
	"context"

	"github.com/google/uuid"

	"wmesh/factory/internal/platform/audit"
	"wmesh/factory/internal/platform/domain"
	"wmesh/factory/internal/store"
)

// MaxFSBatch 一次批量删除最多带的节点数；文件夹里面的不算。
const MaxFSBatch = 1000

// 被拒时最多带回的占用项数，和每项最多带回的工程名数。
const (
	fsBlockerShown  = 50 // 占用项最多带回这么多，其余只报总数
	fsReferrerShown = 5  // 每个占用项最多带回这么多工程名
)

// FSDeleteItem 是批量删除里的一项：删哪个节点，以及网页看到的修订。
type FSDeleteItem struct {
	NodeID   uuid.UUID // 要删的目录节点
	Expected int64     // 文件的期望修订；零或文件夹不核
}

// FSBlocker 是批量删除里删不了的一个文件，以及仍占着它的工程。
type FSBlocker struct {
	Name   string   `json:"name"`   // 删不了的文件显示名
	Code   string   `json:"code"`   // 它的只读编号
	UsedBy []string `json:"usedBy"` // 仍占着它的工程名，只带前几个
}

// FSBlockedError 是批量删除整体被拒的原因：有文件仍被工程占着；对外仍算仍被引用。
type FSBlockedError struct {
	Blockers []FSBlocker // 占用项，只带前一批
	Total    int         // 占用项总数
}

// Error 对外的句子和仍被引用同一句，前端按它翻译。
func (e *FSBlockedError) Error() string { return domain.ErrReferenced.Error() }

// Unwrap 让上层仍能按仍被引用来判断和选状态码。
func (e *FSBlockedError) Unwrap() error { return domain.ErrReferenced }

// 预检过的一支：节点本身，以及直接选中的文件带来的期望修订。
type fsDeleteTop struct {
	node     FSNode // 要删的节点
	expected int64  // 文件的期望修订；零不核
}

// DeleteFSNodes 批量删目录节点：整批先预检权限、修订和引用，有一个删不了就一个都不删，并带回占用项；预检过了再逐个删。
func (s *Assets) DeleteFSNodes(ctx context.Context, token string, items []FSDeleteItem) error {
	// 核对登录仍有效，后面的操作都靠这次会话。
	acc, err := s.RequireActive(ctx, token)
	// 登录已失效则拒绝，避免未登录的人继续。
	if err != nil {
		return err
	}
	// 去重并去掉已被选中上级盖住的，顺带核根、平台副本和写权限。
	tops, err := s.pickFSTops(ctx, token, acc, items)
	// 有节点读不到、不能动或无权，整批拒绝。
	if err != nil {
		return err
	}
	// 准备收占用项，整批查完再决定。
	blocked := &FSBlockedError{}
	// 逐支预检，把删不了的都收齐。
	for _, t := range tops {
		// 记下查这一支之前的数量，好知道这一支有没有占用。
		before := blocked.Total
		// 这一支查不清、无权或修订对不上就整批拒绝。
		if err := s.collectFSBlockers(ctx, acc, t.node, t.expected, blocked); err != nil {
			// 删除被拒时补记审计，节点先留着。
			_ = s.audit(ctx, &acc.ID, nil, "delete_fs", t.node.ID.String(), audit.Deny)
			return err
		}
		// 这一支里有占用，记一条拒绝。
		if blocked.Total > before {
			// 删除被拒时补记审计，节点先留着。
			_ = s.audit(ctx, &acc.ID, nil, "delete_fs", t.node.ID.String(), audit.Deny)
		}
	}
	// 有一个删不了就一个都不删，把占用项带回去。
	if blocked.Total > 0 {
		return blocked
	}
	// 预检已过，逐支删掉。
	for _, t := range tops {
		// 直接选中的文件带了期望修订，按修订删，别人刚改过的不删。
		if t.node.NodeKind == store.FSNodeFile && t.expected > 0 && t.node.AssetID != nil {
			// 带上期望修订去删资产，出错就停，已删的不回滚。
			if err := s.deleteAsset(ctx, token, *t.node.AssetID, t.expected); err != nil {
				return err
			}
			continue
		}
		// 文件夹和没带修订的文件按原顺序递归删，出错就停，已删的不回滚。
		if err := s.deleteFSTree(ctx, token, acc, t.node); err != nil {
			return err
		}
	}
	return nil
}

// pickFSTops 读出要删的节点，去重，并去掉上级也在这批里的；根、平台副本、无权或读不到就拒绝。
func (s *Assets) pickFSTops(ctx context.Context, token string, acc Account, items []FSDeleteItem) ([]fsDeleteTop, error) {
	// 按身份记下这批节点，顺带去重。
	picked := make(map[uuid.UUID]fsDeleteTop, len(items))
	// 保留调用方给的顺序。
	order := make([]uuid.UUID, 0, len(items))
	// 逐个读出节点并核能不能动。
	for _, it := range items {
		// 重复给的只算一次。
		if _, ok := picked[it.NodeID]; ok {
			continue
		}
		// 读出目录节点，没有则不能删。
		n, err := s.store.FSNodeByID(ctx, it.NodeID)
		// 节点读不到则记拒绝。
		if err != nil {
			// 删除被拒时补记审计，节点先留着。
			_ = s.audit(ctx, &acc.ID, nil, "delete_fs", it.NodeID.String(), audit.Deny)
			return nil, err
		}
		// 根节点和平台副本不能从厂端目录删。
		if n.ParentID == nil || n.TreeLevel == store.FSTreePlatform {
			// 删除被拒时补记审计，节点先留着。
			_ = s.audit(ctx, &acc.ID, nil, "delete_fs", it.NodeID.String(), audit.Deny)
			return nil, domain.ErrForbidden
		}
		// 这棵树只读或不是主人则记拒绝。
		if err := s.canWriteFSAs(ctx, token, acc, n); err != nil {
			// 删除被拒时补记审计，节点先留着。
			_ = s.audit(ctx, &acc.ID, nil, "delete_fs", it.NodeID.String(), audit.Deny)
			return nil, err
		}
		// 记下这个节点和它的期望修订。
		picked[it.NodeID] = fsDeleteTop{node: n, expected: it.Expected}
		// 记下它的位置。
		order = append(order, it.NodeID)
	}
	// 上级的父节点查过就记下，同一文件夹里的兄弟不用重复查。
	parentOf := make(map[uuid.UUID]*uuid.UUID)
	// 准备收真正要删的各支。
	tops := make([]fsDeleteTop, 0, len(order))
	// 逐个往上找，上级也在这批里的就不单独删。
	for _, id := range order {
		// 先当它没被盖住。
		covered := false
		// 从父节点起一路往上。
		for p := picked[id].node.ParentID; p != nil; {
			// 上级也在这批里，删上级时会连带删掉它。
			if _, ok := picked[*p]; ok {
				// 记下被盖住，不用再往上找。
				covered = true
				break
			}
			// 这一级的父节点还没查过就去读一次。
			if _, ok := parentOf[*p]; !ok {
				// 读出上级节点。
				up, err := s.store.FSNodeByID(ctx, *p)
				// 上级读不到就整批拒绝。
				if err != nil {
					return nil, err
				}
				// 记下它的父节点。
				parentOf[*p] = up.ParentID
			}
			// 再往上一级。
			p = parentOf[*p]
		}
		// 没被盖住的才单独删。
		if !covered {
			// 收进要删的各支。
			tops = append(tops, picked[id])
		}
	}
	return tops, nil
}

// collectFSBlockers 只读递归查一支里每个文件：缺资产、读不到、无权或修订对不上直接报错；仍被引用的收进占用项。
// expected 只对直接选中的文件有效，文件夹里面的不核修订。
func (s *Assets) collectFSBlockers(ctx context.Context, acc Account, n FSNode, expected int64, out *FSBlockedError) error {
	// 文件夹往下逐个查。
	if n.NodeKind != store.FSNodeFile {
		// 读出直接下级。
		kids, err := s.store.ListFSChildren(ctx, n.ID)
		// 下级读失败则不敢放行，整体拒绝。
		if err != nil {
			return err
		}
		// 逐个下级往下查，里面的文件不核修订。
		for _, k := range kids {
			// 下层查不清就停。
			if err := s.collectFSBlockers(ctx, acc, k, 0, out); err != nil {
				return err
			}
		}
		return nil
	}
	// 文件节点缺资产就算不过，和单删文件同一口径。
	if n.AssetID == nil {
		return domain.ErrNotFound
	}
	// 读本厂原件元数据，读不到就删不了。
	cur, err := s.loadCheckedMeta(ctx, *n.AssetID)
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
	// 带了期望修订就先比一次，别人刚改过就整批不删，提示刷新。
	if expected > 0 && cur.Revision != expected {
		return domain.ErrRevisionConflict
	}
	// 查是否仍被工程钉着。
	used, err := s.store.AssetIsReferenced(ctx, cur.ID)
	// 引用关系查不清则先不删。
	if err != nil {
		return err
	}
	// 没被钉着就可删。
	if !used {
		return nil
	}
	// 记一个占用项。
	out.Total++
	// 带回的占用项够多了就只计数。
	if len(out.Blockers) >= fsBlockerShown {
		return nil
	}
	// 查是哪些工程占着它。
	names, err := s.store.AssetReferrerNames(ctx, cur.ID, fsReferrerShown)
	// 查不出来就拒绝，不带回残缺的占用项。
	if err != nil {
		return err
	}
	// 收进占用项。
	out.Blockers = append(out.Blockers, FSBlocker{Name: cur.Name, Code: cur.Code, UsedBy: names})
	return nil
}
