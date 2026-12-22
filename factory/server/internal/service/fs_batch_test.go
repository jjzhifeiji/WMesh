// 本厂目录批量删除：整批预检、带回占用项、平台副本拒绝、修订对不上拒绝。
package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"wmesh/factory/internal/platform/domain"
	"wmesh/factory/internal/platform/id"
	factory "wmesh/factory/internal/service"
	"wmesh/factory/internal/store"
)

// 验批量删除整批预检：仍被引用、带平台副本、修订对不上都一个不删；解除后一次删净。
func TestFactoryFSBatchDelete(t *testing.T) {
	// 准备贯穿本用例的上下文，不设截止时间。
	ctx := context.Background()
	// 起一套隔离厂库，起不来则本用例没有库可测。
	h := New(t)
	// 开通本厂，供后面步骤使用，失败则前提断了。
	seed, fac, err := h.Provision(ctx, "sa", "超管")
	// 开通本厂没成功，后面的断言就没有依据。
	if err != nil {
		// 开通本厂失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 激活账号没成功，后面的断言就没有依据。
	if err := seedPass(ctx, fac, "sa", "sa-pass"); err != nil {
		// 激活账号失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 登录取会话，供后面步骤使用，失败则前提断了。
	sa := mustLogin(t, ctx, fac, "sa", "sa-pass")
	// 建人并授角色，供后面步骤使用，失败则前提断了。
	pe := mustCreateRole(t, ctx, fac, sa, "pe", "pe-pass", factory.RoleOrgAdmin)
	// 用直属上下文写工艺，不把它挂到车间。
	direct := factory.WorkContext{}
	// 不被任何工程引用的工艺。
	free, err := fac.CreateFactoryProcess(ctx, pe.tok, direct, "a-未引用", []byte("free"))
	// 建未引用工艺没成功，后面的断言就没有依据。
	if err != nil {
		// 建未引用工艺失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 稍后被工程钉住的工艺。
	used, err := fac.CreateFactoryProcess(ctx, pe.tok, direct, "b-被引用", []byte("used"))
	// 建被引用工艺没成功，后面的断言就没有依据。
	if err != nil {
		// 建被引用工艺失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 放进文件夹的工艺，验文件夹连带删。
	inner, err := fac.CreateFactoryProcess(ctx, pe.tok, direct, "c-夹内", []byte("inner"))
	// 建夹内工艺没成功，后面的断言就没有依据。
	if err != nil {
		// 建夹内工艺失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 发布后才能被工程依赖。
	pub, err := fac.PublishAsset(ctx, pe.tok, used.ID, used.Revision)
	// 发布没成功，后面的断言就没有依据。
	if err != nil {
		// 发布失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 建一条钉住工艺的工程，造出引用。
	proj, err := fac.CreateFactoryProject(ctx, pe.tok, direct, "钉工程", []byte(`[]`), []factory.AssetDep{{
		ID: pub.ID, Revision: pub.Revision, Digest: pub.Digest,
	}})
	// 建工程没成功，后面的断言就没有依据。
	if err != nil {
		// 建工程失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 下发一条带文件夹的平台级工艺，造出本厂的平台副本夹。
	platFolder := factory.FSFolderHint{ID: id.New(), Name: "平台夹"}
	// 平台级工艺挂在这个文件夹下。
	deliverPlatProc(t, ctx, fac, seed, platProc("平台工艺", 1, []byte("plat"), platFolder))
	// 按资产找目录文件，批量删要给节点身份。
	fileOf := func(a factory.Asset) uuid.UUID {
		// 按资产找文件节点，找不到就没法批量删。
		file, err := fac.Store().FSFileByAsset(ctx, a.ID)
		// 找文件节点没成功，后面的断言就没有依据。
		if err != nil {
			// 找文件节点失败即停，不能把这一步的失败当成通过。
			t.Fatal(err)
		}
		return file.ID
	}
	// 记下两个直接删的工艺的目录文件。
	freeFile, usedFile := fileOf(free), fileOf(used)
	// 读出未引用工艺所在的厂级文件夹，待删夹建在同一处。
	freeNode, err := fac.Store().FSNodeByID(ctx, freeFile)
	// 读节点没成功或它没有父节点，后面没处建夹。
	if err != nil || freeNode.ParentID == nil {
		// 读节点失败即停，不能把这一步的失败当成通过。
		t.Fatalf("free node %+v %v", freeNode, err)
	}
	// 建一个文件夹，夹内工艺放进去。
	folder, err := fac.CreateFSFolder(ctx, pe.tok, *freeNode.ParentID, "待删夹")
	// 新建文件夹没成功，后面的断言就没有依据。
	if err != nil {
		// 新建文件夹失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 把夹内工艺挂进文件夹。
	if _, err := fac.MoveAssetInto(ctx, pe.tok, inner.ID, folder.ID); err != nil {
		// 挂进文件夹失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 确认三个工艺和文件夹都还在。
	allStay := func(step string) {
		// 逐个确认工艺都还在。
		for _, a := range []factory.Asset{free, used, inner} {
			// 读不到资产就说明已被删掉。
			if _, err := fac.GetAsset(ctx, pe.tok, a.ID); err != nil {
				// 工艺被删就停，被拒的批量删除动了东西。
				t.Fatalf("%s: asset %s gone: %v", step, a.Name, err)
			}
		}
		// 文件夹节点本身也应还在。
		if _, err := fac.Store().FSNodeByID(ctx, folder.ID); err != nil {
			// 文件夹没了就停，被拒的批量删除动了东西。
			t.Fatalf("%s: folder gone: %v", step, err)
		}
	}
	// 三项一起删，其中一个仍被工程钉着，应整批被拒。
	err = fac.DeleteFSNodes(ctx, pe.tok, []factory.FSDeleteItem{{NodeID: freeFile}, {NodeID: folder.ID}, {NodeID: usedFile}})
	// 准备认出占用项。
	var blocked *factory.FSBlockedError
	// 应是仍被引用并带回占用项，放行或错类都算没拦住。
	if !errors.Is(err, domain.ErrReferenced) || !errors.As(err, &blocked) {
		// 没被整批拒绝就停，批量删除不是整体操作。
		t.Fatalf("batch delete: %v", err)
	}
	// 占用项应只有被钉的那个工艺，并点名钉它的工程。
	if blocked.Total != 1 || len(blocked.Blockers) != 1 || blocked.Blockers[0].Name != "b-被引用" ||
		len(blocked.Blockers[0].UsedBy) != 1 || blocked.Blockers[0].UsedBy[0] != "钉工程" {
		// 占用项对不上就停，前端拿不到该提示的工程。
		t.Fatalf("blockers %+v", blocked)
	}
	// 被拒后一个都不该删。
	allStay("blocked")
	// 选中里带了平台副本夹，应整批拒绝为无权。
	err = fac.DeleteFSNodes(ctx, pe.tok, []factory.FSDeleteItem{{NodeID: freeFile}, {NodeID: platFolder.ID}})
	// 放行或错类都算没拦住平台副本。
	if !errors.Is(err, domain.ErrForbidden) {
		// 没被拒就停，平台副本不能从厂端删。
		t.Fatalf("batch with platform replica: %v", err)
	}
	// 被拒后一个都不该删。
	allStay("platform")
	// 平台副本夹也应还在。
	if n, err := fac.Store().FSNodeByID(ctx, platFolder.ID); err != nil || n.TreeLevel != store.FSTreePlatform {
		// 平台副本夹没了或不是平台级就停，前提或结果不对。
		t.Fatalf("platform folder %+v %v", n, err)
	}
	// 直接选中的文件带了旧修订，应整批拒绝为修订冲突。
	err = fac.DeleteFSNodes(ctx, pe.tok, []factory.FSDeleteItem{{NodeID: folder.ID}, {NodeID: freeFile, Expected: free.Revision + 1}})
	// 放行或错类都算没核修订。
	if !errors.Is(err, domain.ErrRevisionConflict) {
		// 没被拒就停，旧页面会删掉别人刚改过的件。
		t.Fatalf("batch with stale revision: %v", err)
	}
	// 被拒后一个都不该删。
	allStay("revision")
	// 删掉钉住它的工程，解除阻塞。
	if err := fac.DeleteAsset(ctx, pe.tok, proj.ID); err != nil {
		// 删工程失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 读出发布后的当前修订，带对的修订去删。
	cur, err := fac.GetAsset(ctx, pe.tok, used.ID)
	// 读当前修订没成功，后面的断言就没有依据。
	if err != nil {
		// 读资产失败即停，不能把这一步的失败当成通过。
		t.Fatal(err)
	}
	// 带对的修订、不带修订、重复项和文件夹一起给，都应照常删净。
	err = fac.DeleteFSNodes(ctx, pe.tok, []factory.FSDeleteItem{
		{NodeID: usedFile, Expected: cur.Revision}, {NodeID: freeFile}, {NodeID: freeFile}, {NodeID: folder.ID},
	})
	// 解除引用后仍删不掉就是预检拦得太宽。
	if err != nil {
		// 批量删除失败即停，不能把这一步的失败当成通过。
		t.Fatalf("batch after unref: %v", err)
	}
	// 逐个确认三个工艺都已删掉。
	for _, a := range []factory.Asset{free, used, inner} {
		// 读资产应被拒为找不到，还在就是没删。
		if _, err := fac.GetAsset(ctx, pe.tok, a.ID); !errors.Is(err, domain.ErrNotFound) {
			// 工艺还在就停，批量删除没有删净。
			t.Fatalf("asset %s should be gone: %v", a.Name, err)
		}
	}
	// 文件夹节点也应一起删掉。
	if _, err := fac.Store().FSNodeByID(ctx, folder.ID); !errors.Is(err, domain.ErrNotFound) {
		// 文件夹还在就停，批量删除没有连带删夹。
		t.Fatalf("folder should be gone: %v", err)
	}
}
