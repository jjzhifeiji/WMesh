// 免登录发布：不带会话能发包、看发布列表；坏会话、别的管理操作照旧要登录。
package service_test

import (
	"context"
	"errors"
	"testing"

	"wmesh/global/internal/platform/domain"
	global "wmesh/global/internal/service"
)

// 免登录发布只放开发包这几步，规则不变，别的仍要管理员。
func TestOpenDeploy(t *testing.T) {
	// 准备本测上下文，没有它库和服务都开不了。
	ctx := context.Background()
	// 起云端库和服务，起不来整段验收作废。
	h := New(t)
	// 立云端超管失败就停，后面要用它验带会话照常能发。
	if err := h.WAN.BootstrapAdmin(ctx, "w", "wan-secret"); err != nil {
		// 不符即停：立云端超管失败。
		t.Fatal(err)
	}

	// 默认关：不带会话发包要登录。
	if _, err := h.WAN.PublishSoftware(ctx, "", global.SoftwareClientAPK, "6.1.0", 3, []byte("apk-3")); !errors.Is(err, domain.ErrUnauthorized) {
		// 不符即停：没开也放行了。
		t.Fatalf("closed publish %v", err)
	}

	// 打开免登录发布。
	h.WAN.Updates.SetOpenDeploy(true)

	// 打开后不带会话能发。
	if _, err := h.WAN.PublishSoftware(ctx, "", global.SoftwareClientAPK, "6.1.0", 3, []byte("apk-3")); err != nil {
		// 不符即停：开了仍发不出去。
		t.Fatalf("open publish %v", err)
	}
	// 不带会话能看发布列表，脚本靠它比对。
	rows, err := h.WAN.ListSoftwareReleases(ctx, "", global.SoftwareClientAPK)
	// 读不到或不是刚发的那版就停。
	if err != nil || len(rows) != 1 || rows[0].Version != 3 {
		// 不符即停：列表不对。
		t.Fatalf("open list %+v %v", rows, err)
	}
	// 接口层读包前的检查也放行。
	if err := h.WAN.Updates.RequireDeployer(ctx, ""); err != nil {
		// 不符即停：读包前就被拒。
		t.Fatalf("open deployer %v", err)
	}

	// 发布规则不变：旧版拒。
	if _, err := h.WAN.PublishSoftware(ctx, "", global.SoftwareClientAPK, "6.0.9", 2, []byte("apk-2")); !errors.Is(err, domain.ErrStaleRevision) {
		// 不符即停：旧版被收下。
		t.Fatalf("open stale %v", err)
	}
	// 同版换摘要拒，原件不动。
	if _, err := h.WAN.PublishSoftware(ctx, "", global.SoftwareClientAPK, "6.1.0", 3, []byte("apk-3-other")); !errors.Is(err, domain.ErrIntegrity) {
		// 不符即停：同版不同摘要被收下。
		t.Fatalf("open integrity %v", err)
	}
	// 同版同摘要补传照常成功。
	if _, err := h.WAN.PublishSoftware(ctx, "", global.SoftwareClientAPK, "6.1.0", 3, []byte("apk-3")); err != nil {
		// 不符即停：补传失败。
		t.Fatalf("open same digest %v", err)
	}

	// 带了坏会话不放行：免登录只认「没带」。
	if _, err := h.WAN.PublishSoftware(ctx, "bogus", global.SoftwareClientAPK, "6.1.1", 4, []byte("apk-4")); !errors.Is(err, domain.ErrUnauthorized) {
		// 不符即停：坏会话被放行。
		t.Fatalf("bogus token publish %v", err)
	}
	// 接口层检查同样拒坏会话。
	if err := h.WAN.Updates.RequireDeployer(ctx, "bogus"); !errors.Is(err, domain.ErrUnauthorized) {
		// 不符即停：坏会话被放行。
		t.Fatalf("bogus deployer %v", err)
	}

	// 清旧包借了列表，也要单独核登录。
	if _, err := h.WAN.Updates.PruneSoftware(ctx, "", ""); !errors.Is(err, domain.ErrUnauthorized) {
		// 不符即停：不登录也能清。
		t.Fatalf("open prune %v", err)
	}
	// 删包仍要登录。
	if err := h.WAN.Updates.DeleteSoftware(ctx, "", global.SoftwareClientAPK, 3); !errors.Is(err, domain.ErrUnauthorized) {
		// 不符即停：不登录也能删。
		t.Fatalf("open delete %v", err)
	}
	// 别的管理操作仍要登录。
	if _, err := h.WAN.CreateFactory(ctx, "", "厂X", "sa-x", "超管X"); !errors.Is(err, domain.ErrUnauthorized) {
		// 不符即停：不登录也能建厂。
		t.Fatalf("open create factory %v", err)
	}

	// 登录拿会话，验带会话照常能发。
	tok, err := h.WAN.Login(ctx, "w", "wan-secret")
	// 登录失败就停。
	if err != nil {
		// 不符即停：登录失败。
		t.Fatal(err)
	}
	// 带管理员会话照常能发。
	if _, err := h.WAN.PublishSoftware(ctx, tok, global.SoftwareClientAPK, "6.1.1", 4, []byte("apk-4")); err != nil {
		// 不符即停：管理员发不出去。
		t.Fatalf("admin publish %v", err)
	}
}
