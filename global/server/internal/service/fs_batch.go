package service

import (
	"context"

	"github.com/google/uuid"

	"wmesh/global/internal/platform/audit"
	"wmesh/global/internal/platform/domain"
	"wmesh/global/internal/store"
)

// MaxFSBatch 一次批量删除最多带的节点数；文件夹里面的不算。
const MaxFSBatch = 1000

// 被拒时最多带回的占用项数，和每项最多带回的工程名数。
const (
	fsBlockerShown  = 50 // 占用项最多带回这么多，其余只报总数
	fsReferrerShown = 5  // 每个占用项最多带回这么多工程名
)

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

// DeleteFSNodes 批量删目录节点：整批先预检，有一个删不了就一个都不删，并带回占用项；预检过了再逐个删。
func (s *Assets) DeleteFSNodes(ctx context.Context, token string, ids []uuid.UUID) error {
	// 核对当前管理员会话。
	admin, err := s.RequireAdmin(ctx, token)
	// 无效就不能继续，不当已经登录。
	if err != nil {
		// 批量删被拒就留审计。
		_ = s.audit(ctx, nil, nil, nil, "delete_fs", "batch", audit.Deny)
		return err
	}
	// 去重并去掉已被选中上级盖住的，剩下的才是真正要删的各支。
	tops, err := s.pickFSTops(ctx, admin.ID, ids)
	// 有节点读不到或选中了根，整批拒绝。
	if err != nil {
		return err
	}
	// 准备收占用项，整批查完再决定。
	blocked := &FSBlockedError{}
	// 逐支预检，把删不了的都收齐。
	for _, n := range tops {
		// 记下查这一支之前的数量，好知道这一支有没有占用。
		before := blocked.Total
		// 这一支查不清就整批拒绝，不能当成可删。
		if err := s.collectFSBlockers(ctx, n, blocked); err != nil {
			// 批量删被拒就留审计。
			_ = s.audit(ctx, &admin.ID, nil, nil, "delete_fs", n.ID.String(), audit.Deny)
			return err
		}
		// 这一支里有占用，记一条拒绝。
		if blocked.Total > before {
			// 批量删被拒就留审计。
			_ = s.audit(ctx, &admin.ID, nil, nil, "delete_fs", n.ID.String(), audit.Deny)
		}
	}
	// 有一个删不了就一个都不删，把占用项带回去。
	if blocked.Total > 0 {
		return blocked
	}
	// 预检已过，逐支递归删掉。
	for _, n := range tops {
		// 删到一半出错就停，已删的不回滚。
		if err := s.deleteFSTree(ctx, token, admin.ID, n); err != nil {
			return err
		}
	}
	return nil
}

// pickFSTops 读出要删的节点，去重，并去掉上级也在这批里的；选中了根或读不到就拒绝。
func (s *Assets) pickFSTops(ctx context.Context, adminID uuid.UUID, ids []uuid.UUID) ([]FSNode, error) {
	// 按身份记下这批节点，顺带去重。
	picked := make(map[uuid.UUID]FSNode, len(ids))
	// 保留调用方给的顺序。
	order := make([]uuid.UUID, 0, len(ids))
	// 逐个读出节点。
	for _, id := range ids {
		// 重复给的只算一次。
		if _, ok := picked[id]; ok {
			continue
		}
		// 按目录节点处理。
		n, err := s.store.FSNodeByID(ctx, id)
		// 读不到就整批拒绝。
		if err != nil {
			// 批量删被拒就留审计。
			_ = s.audit(ctx, &adminID, nil, nil, "delete_fs", id.String(), audit.Deny)
			return nil, err
		}
		// 根不能删，选中了根就整批拒绝。
		if n.ParentID == nil {
			// 批量删被拒就留审计。
			_ = s.audit(ctx, &adminID, nil, nil, "delete_fs", id.String(), audit.Deny)
			return nil, domain.ErrForbidden
		}
		// 记下这个节点。
		picked[id] = n
		// 记下它的位置。
		order = append(order, id)
	}
	// 上级的父节点查过就记下，同一文件夹里的兄弟不用重复查。
	parentOf := make(map[uuid.UUID]*uuid.UUID)
	// 准备收真正要删的各支。
	tops := make([]FSNode, 0, len(order))
	// 逐个往上找，上级也在这批里的就不单独删。
	for _, id := range order {
		// 先当它没被盖住。
		covered := false
		// 从父节点起一路往上。
		for p := picked[id].ParentID; p != nil; {
			// 上级也在这批里，删上级时会连带删掉它。
			if _, ok := picked[*p]; ok {
				// 记下被盖住，不用再往上找。
				covered = true
				break
			}
			// 这一级的父节点还没查过就去读一次。
			if _, ok := parentOf[*p]; !ok {
				// 按目录节点处理。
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

// collectFSBlockers 递归查一支里每个文件：缺资产或摘要不符直接报错；仍被引用的收进占用项。
func (s *Assets) collectFSBlockers(ctx context.Context, n FSNode, out *FSBlockedError) error {
	// 文件夹往下逐个查。
	if n.NodeKind != store.FSNodeFile {
		// 列出直接孩子。
		kids, err := s.store.ListFSChildren(ctx, n.ID)
		// 列出失败就拒绝，查不全不能放行删除。
		if err != nil {
			return err
		}
		// 逐个子项往下查。
		for _, k := range kids {
			// 下层查不清就停。
			if err := s.collectFSBlockers(ctx, k, out); err != nil {
				return err
			}
		}
		return nil
	}
	// 文件节点缺资产就算不过，和单删文件同一口径。
	if n.AssetID == nil {
		return domain.ErrNotFound
	}
	// 装入并核对摘要，对不上不能删。
	a, err := s.loadChecked(ctx, *n.AssetID)
	// 摘要或状态不符就拒绝。
	if err != nil {
		return err
	}
	// 查是否仍被工程依赖。
	used, err := s.store.AssetIsReferenced(ctx, a.ID)
	// 查不出来就拒绝，不能当没被引用。
	if err != nil {
		return err
	}
	// 没被引用就可删。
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
	names, err := s.store.AssetReferrerNames(ctx, a.ID, fsReferrerShown)
	// 查不出来就拒绝，不带回残缺的占用项。
	if err != nil {
		return err
	}
	// 收进占用项。
	out.Blockers = append(out.Blockers, FSBlocker{Name: a.Name, Code: a.Code, UsedBy: names})
	return nil
}
