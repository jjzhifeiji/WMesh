// HTTP 适配：厂端旧文件导入的单条覆盖目标。
package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"wmesh/factory/internal/httpapi"
	"wmesh/factory/internal/hub"
	"wmesh/factory/internal/platform/id"
	"wmesh/factory/internal/platform/testpg"
)

// 单份带回的目标身份要从接口传到业务：漏传就会悄悄退回按名字找。
func TestLegacyImportTargetHTTP(t *testing.T) {
	// 连上测试库并建枢纽，连不上就停测。
	h, err := hub.New(testpg.AdminDSN())
	// 测试库连不上则停测。
	if err != nil {
		// 与预期不符就停测，避免后面连环误判。
		t.Fatalf("hub: %v", err)
	}
	// 为本测单独分配工厂，避免和别的库串。
	fid := id.New()
	// 测完删掉临时工厂并关掉枢纽。
	t.Cleanup(func() {
		// 删掉这个测试工厂，避免库一直留着。
		_ = h.Drop(fid)
		// 关掉枢纽，释放测试占用的连接。
		h.Close()
	})
	// 拉起临时服务，测完由清理关掉。
	srv := httptest.NewServer(httpapi.New(h, "").Router())
	// 测完关闭临时服务，把端口让出来。
	t.Cleanup(srv.Close)
	// 拼出本厂前缀，后面的路径都接在后面。
	base := "/v1/factories/" + fid.String()
	// 按约定身份建厂，初始超管当场有效。
	svc, _ := enrollSA(t, h, fid)
	// 发过本厂短码才建得了工艺。
	if err := svc.Store().PutFactoryShortCode(context.Background(), "F01"); err != nil {
		// 与预期不符就停测。
		t.Fatalf("short code: %v", err)
	}
	// 登录网页并取回会话。
	tok := loginWeb(t, srv, base, "sa", "secret")

	// 工艺带无效目标单条覆盖，应按这一份拒绝并说明目标不对。
	code, body := do(t, srv, "POST", base+"/legacy-import", tok, `{"processes":[{"path":"a.json","content":"{}","overwrite":true,"targetId":"not-a-uuid"}],"projects":[]}`)
	// 不是 200 或没给出目标无效的原因就停测。
	if code != http.StatusOK || !strings.Contains(body, `"reason":"invalid target"`) {
		// 工艺的目标身份没传到业务，带上现场停测。
		t.Fatalf("process target %d %s", code, body)
	}
	// 工程走另一处传参，同样要拒绝。
	code, body = do(t, srv, "POST", base+"/legacy-import", tok, `{"processes":[],"projects":[{"path":"p.json","content":"{}","overwrite":true,"targetId":"not-a-uuid"}]}`)
	// 不是 200 或没给出目标无效的原因就停测。
	if code != http.StatusOK || !strings.Contains(body, `"reason":"invalid target"`) {
		// 工程的目标身份没传到业务，带上现场停测。
		t.Fatalf("project target %d %s", code, body)
	}
}
