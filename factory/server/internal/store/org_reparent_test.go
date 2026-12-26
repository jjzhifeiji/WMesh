// 组织改挂的并发验收：反向互挂恰好一边成功，树不成环。
package store_test

import (
	"context"
	"errors"
	"testing"

	"wmesh/factory/internal/platform/domain"
	"wmesh/factory/internal/platform/testpg"
	"wmesh/factory/internal/store"
)

// 两个节点同时反向互挂，恰好一边成功、另一边按成环拒绝，树不会成环。
func TestReparentOrgUnitRace(t *testing.T) {
	// 测试没有取消信号，用空白上下文即可。
	ctx := context.Background()
	// 单独起一套厂库，免得用例互相踩到。
	facDB, facID := testpg.Fresh(t)
	// 按这家厂的稳定身份打开库。
	s := store.Open(facDB, facID)
	// 多跑几轮才压得出交错。
	for round := range raceRounds {
		// 建甲节点，先挂在厂直属。
		a, err := s.CreateOrgUnit(ctx, "甲", nil)
		// 建节点失败就停测，避免后面没有前提。
		if err != nil {
			// 建甲失败就停测。
			t.Fatalf("round %d a: %v", round, err)
		}
		// 建乙节点，和甲互不隶属。
		b, err := s.CreateOrgUnit(ctx, "乙", nil)
		// 建节点失败就停测，避免后面没有前提。
		if err != nil {
			// 建乙失败就停测。
			t.Fatalf("round %d b: %v", round, err)
		}
		// 一边把甲挂到乙下，一边把乙挂到甲下。
		errs := raceTwo(
			// 甲挂到乙下。
			func() error { return s.ReparentOrgUnit(ctx, a.ID, &b.ID) },
			// 乙挂到甲下。
			func() error { return s.ReparentOrgUnit(ctx, b.ID, &a.ID) },
		)
		// 先到的成功，后到的必须看见成环。
		if !(errs[0] == nil && errors.Is(errs[1], domain.ErrCycle)) && !(errs[1] == nil && errors.Is(errs[0], domain.ErrCycle)) {
			// 两边都成或都不成就停测。
			t.Fatalf("round %d: %v / %v", round, errs[0], errs[1])
		}
	}
}
