// 平台级目录批量删除：整批预检、带回占用项、去重和上级盖住下级。
package service_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"wmesh/global/internal/platform/domain"
	global "wmesh/global/internal/service"
)

// 验批量删除整批预检：有一个仍被引用就一个都不删并带回占用工程；选中根整批拒绝；解除后一次删净。
func TestPlatformFSBatchDelete(t *testing.T) {
	// 准备本测上下文，没有它库和服务都开不了。
	ctx := context.Background()
	// 起云端库和服务，起不来整段验收作废。
	h := New(t)
	// 立云端超管失败就停，立不住后面没有人能登录。
	if err := h.WAN.BootstrapAdmin(ctx, "w", "wan-secret"); err != nil {
		// 不符即停：立云端超管失败。
		t.Fatal(err)
	}
	// 登录拿会话，没有票后面接口都进不去。
	tok, err := h.WAN.Login(ctx, "w", "wan-secret")
	// 登录拿会话失败就停，没有票后面接口都进不去。
	if err != nil {
		// 不符即停：登录拿会话失败。
		t.Fatal(err)
	}
	// 不被任何工程引用的工艺。
	free, err := h.WAN.CreatePlatformProcess(ctx, tok, "a-未引用", []byte("body"))
	// 新建未引用工艺失败就停，没有它验不了整批不删。
	if err != nil {
		// 不符即停：新建未引用工艺失败。
		t.Fatal(err)
	}
	// 稍后被工程钉住的工艺。
	used, err := h.WAN.CreatePlatformProcess(ctx, tok, "b-被引用", []byte("body"))
	// 新建被引用工艺失败就停，没有它造不出阻塞。
	if err != nil {
		// 不符即停：新建被引用工艺失败。
		t.Fatal(err)
	}
	// 放进文件夹的工艺，验文件夹连带删和上级盖住下级。
	inner, err := h.WAN.CreatePlatformProcess(ctx, tok, "c-夹内", []byte("body"))
	// 新建夹内工艺失败就停，没有它验不了连带删。
	if err != nil {
		// 不符即停：新建夹内工艺失败。
		t.Fatal(err)
	}
	// 发布后才能被工程依赖。
	pub, err := h.WAN.PublishPlatformAsset(ctx, tok, used.ID, used.Revision)
	// 发布失败就停，发不出去工程钉不住它。
	if err != nil {
		// 不符即停：发布资产失败。
		t.Fatal(err)
	}
	// 建一条钉住工艺的工程，造出引用。
	proj, err := h.WAN.CreatePlatformProject(ctx, tok, "钉工程", []byte(`[]`), []global.AssetDep{{ID: pub.ID, Revision: pub.Revision, Digest: pub.Digest}})
	// 建工程失败就停，没有引用验不了拒绝。
	if err != nil {
		// 不符即停：新建平台工程失败。
		t.Fatal(err)
	}
	// 取工艺目录根，文件夹要建在它下面。
	root, err := h.WAN.Store().EnsureFSRoot(ctx, global.KindProcess)
	// 取根失败就停，没有根建不了文件夹。
	if err != nil {
		// 不符即停：取工艺目录根失败。
		t.Fatal(err)
	}
	// 建一个文件夹，夹内工艺放进去。
	folder, err := h.WAN.CreateFSFolder(ctx, tok, root.ID, "待删夹")
	// 建文件夹失败就停，文件夹建不成验不了连带删。
	if err != nil {
		// 不符即停：建文件夹失败。
		t.Fatal(err)
	}
	// 按资产找目录文件，三个工艺各一个。
	fileOf := func(a global.Asset) uuid.UUID {
		// 按资产找目录文件，找不到就没法批量删。
		file, err := h.WAN.Store().FSFileByAsset(ctx, a.ID)
		// 找目录文件失败就停。
		if err != nil {
			// 不符即停：按资产找目录文件失败。
			t.Fatal(err)
		}
		return file.ID
	}
	// 记下三个工艺的目录文件。
	freeFile, usedFile, innerFile := fileOf(free), fileOf(used), fileOf(inner)
	// 把夹内工艺搬进文件夹。
	if _, err := h.WAN.MoveFSNode(ctx, tok, innerFile, folder.ID); err != nil {
		// 不符即停：移动目录节点失败。
		t.Fatal(err)
	}
	// 确认三个工艺和文件夹都还在。
	allStay := func(step string) {
		// 逐个确认工艺都还在。
		for _, a := range []global.Asset{free, used, inner} {
			// 读取资产失败就说明已被删掉。
			if _, err := h.WAN.GetPlatformAsset(ctx, tok, a.ID); err != nil {
				// 不符即停：被拒的批量删除不该删掉工艺。
				t.Fatalf("%s: asset %s gone: %v", step, a.Name, err)
			}
		}
		// 文件夹节点本身也应还在。
		if _, err := h.WAN.Store().FSNodeByID(ctx, folder.ID); err != nil {
			// 不符即停：被拒的批量删除不该删掉文件夹。
			t.Fatalf("%s: folder gone: %v", step, err)
		}
	}
	// 三项一起删，其中一个仍被工程钉着，应整批被拒。
	err = h.WAN.DeleteFSNodes(ctx, tok, []uuid.UUID{freeFile, folder.ID, usedFile})
	// 准备认出占用项。
	var blocked *global.FSBlockedError
	// 应是仍被引用并带回占用项，放行或错类都算没拦住。
	if !errors.Is(err, domain.ErrReferenced) || !errors.As(err, &blocked) {
		// 不符即停：批量删除没被整批拒绝。
		t.Fatalf("batch delete: %v", err)
	}
	// 占用项应只有被钉的那个工艺，并点名钉它的工程。
	if blocked.Total != 1 || len(blocked.Blockers) != 1 || blocked.Blockers[0].Name != "b-被引用" ||
		len(blocked.Blockers[0].UsedBy) != 1 || blocked.Blockers[0].UsedBy[0] != "钉工程" {
		// 不符即停：占用项对不上。
		t.Fatalf("blockers %+v", blocked)
	}
	// 被拒后一个都不该删。
	allStay("blocked")
	// 选中里带了根，应整批拒绝为无权。
	if err := h.WAN.DeleteFSNodes(ctx, tok, []uuid.UUID{freeFile, root.ID}); !errors.Is(err, domain.ErrForbidden) {
		// 不符即停：带根的批量删除没被拒绝。
		t.Fatalf("batch with root: %v", err)
	}
	// 被拒后一个都不该删。
	allStay("root")
	// 选中里带了不存在的节点，应整批拒绝为找不到。
	if err := h.WAN.DeleteFSNodes(ctx, tok, []uuid.UUID{freeFile, uuid.New()}); !errors.Is(err, domain.ErrNotFound) {
		// 不符即停：带不存在节点的批量删除没被拒绝。
		t.Fatalf("batch with unknown: %v", err)
	}
	// 被拒后一个都不该删。
	allStay("unknown")
	// 删掉钉住它的工程，解除阻塞。
	if err := h.WAN.DeletePlatformAsset(ctx, tok, proj.ID); err != nil {
		// 不符即停：删工程失败。
		t.Fatal(err)
	}
	// 重复给同一项、文件夹和它里面的文件一起给，都应照常删净。
	if err := h.WAN.DeleteFSNodes(ctx, tok, []uuid.UUID{innerFile, folder.ID, freeFile, freeFile, usedFile}); err != nil {
		// 不符即停：解除引用后批量删除失败。
		t.Fatalf("batch after unref: %v", err)
	}
	// 逐个确认三个工艺都已删掉。
	for _, a := range []global.Asset{free, used, inner} {
		// 读取资产应被拒为找不到，还在就是没删。
		if _, err := h.WAN.GetPlatformAsset(ctx, tok, a.ID); !errors.Is(err, domain.ErrNotFound) {
			// 不符即停：工艺应已删掉。
			t.Fatalf("asset %s should be gone: %v", a.Name, err)
		}
	}
	// 文件夹节点也应一起删掉。
	if _, err := h.WAN.Store().FSNodeByID(ctx, folder.ID); !errors.Is(err, domain.ErrNotFound) {
		// 不符即停：文件夹应已删掉。
		t.Fatalf("folder should be gone: %v", err)
	}
}
