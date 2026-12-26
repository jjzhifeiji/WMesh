// 厂端复制工程的目录行为：失败和中断都不留孤儿工艺，工艺副本留在源文件夹，复制用资产名起名。
package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"wmesh/factory/internal/platform/domain"
	factory "wmesh/factory/internal/service"
	"wmesh/factory/internal/store"
)

// copyFSFixture 是一套登录好的库，带工艺和工程两棵树的根。
type copyFSFixture struct {
	h        *Harness         // 夹具，占锁时用它的库
	svc      *factory.Service // 被测服务
	tok      string           // 管理员会话
	procRoot store.FSNode     // 工艺树根
	projRoot store.FSNode     // 工程树根
}

// newCopyFSFixture 起库登录并取出两棵树的根。
func newCopyFSFixture(t *testing.T) copyFSFixture {
	// 标成辅助函数，失败栈落到调用方。
	t.Helper()
	// 夹具不用取消。
	ctx := context.Background()
	// 起一套隔离库。
	h := New(t)
	// 开通本厂。
	_, svc, err := h.Provision(ctx, "sa", "超管")
	// 开通不了就停。
	if err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	// 激活超管。
	if err := seedPass(ctx, svc, "sa", "sa-pass"); err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	// 登录超管，用来建组织管理员。
	sa := mustLogin(t, ctx, svc, "sa", "sa-pass")
	// 厂级工艺工程由组织管理员建。
	tok := mustCreateRole(t, ctx, svc, sa, "pe", "pe-pass", factory.RoleOrgAdmin).tok
	// 逐棵树取根。
	root := func(kind string) store.FSNode {
		// 取不到根后面没有落脚处。
		n, err := svc.Store().EnsureFSRoot(ctx, kind, store.FSTreeFactory, nil)
		// 取根失败就停。
		if err != nil {
			// 带上原因停测。
			t.Fatal(err)
		}
		return n
	}
	// 交回夹具，两棵树的根一并取好。
	return copyFSFixture{h: h, svc: svc, tok: tok, procRoot: root(store.KindProcess), projRoot: root(store.KindProject)}
}

// folder 在父文件夹下建一个文件夹。
func (f copyFSFixture) folder(t *testing.T, parent uuid.UUID, name string) store.FSNode {
	// 标成辅助函数，失败栈落到调用方。
	t.Helper()
	// 走服务入口建夹。
	n, err := f.svc.CreateFSFolder(context.Background(), f.tok, parent, name)
	// 建不成就停。
	if err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	return n
}

// process 建一条可用的普通工艺并挂进文件夹。
func (f copyFSFixture) process(t *testing.T, folder uuid.UUID, name string) factory.Asset {
	// 标成辅助函数，失败栈落到调用方。
	t.Helper()
	// 准备上下文。
	ctx := context.Background()
	// 建一份厂级工艺。
	p, err := f.svc.CreateFactoryProcess(ctx, f.tok, factory.WorkContext{}, name, []byte(`{"current":120}`), store.WeldKindSingle)
	// 建不成就停。
	if err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	// 发布后工程才钉得上。
	p, err = f.svc.PublishAsset(ctx, f.tok, p.ID, p.Revision)
	// 发布失败就停。
	if err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	// 挂进指定文件夹。
	if _, err := f.svc.MoveAssetInto(ctx, f.tok, p.ID, folder); err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	return p
}

// project 建一份钉着这条工艺的工程并挂进文件夹。
func (f copyFSFixture) project(t *testing.T, folder uuid.UUID, name string, proc uuid.UUID) factory.Asset {
	// 标成辅助函数，失败栈落到调用方。
	t.Helper()
	// 准备上下文。
	ctx := context.Background()
	// 正文一条焊道，引用这条工艺。
	p, err := f.svc.CreateFactoryProject(ctx, f.tok, factory.WorkContext{}, name, encWeldBody(proc), nil, store.WeldKindSingle)
	// 建不成或没钉上依赖就停。
	if err != nil || len(p.Deps) != 1 {
		// 带上原因停测。
		t.Fatalf("project %+v %v", p, err)
	}
	// 挂进指定文件夹。
	if _, err := f.svc.MoveAssetInto(ctx, f.tok, p.ID, folder); err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	return p
}

// counts 数资产、工艺目录节点和工程目录节点。
func (f copyFSFixture) counts(t *testing.T) [3]int64 {
	// 标成辅助函数，失败栈落到调用方。
	t.Helper()
	// 依次是资产、工艺节点、工程节点。
	var out [3]int64
	// 一条查询数齐三样。
	if err := f.h.DB.Raw(`SELECT (SELECT count(*) FROM assets), (SELECT count(*) FROM asset_fs_nodes WHERE asset_kind = 'process'), (SELECT count(*) FROM asset_fs_nodes WHERE asset_kind = 'project')`).Row().Scan(&out[0], &out[1], &out[2]); err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	return out
}

// 整夹复制到第二份工程才失败：第一份连带复制出的工艺也要回收。
func TestCopyFSFolderRecyclesCopiedProcesses(t *testing.T) {
	// 准备本测上下文。
	ctx := context.Background()
	// 起库登录。
	f := newCopyFSFixture(t)
	// 第一份工程用的工艺，能复制。
	good := f.process(t, f.procRoot.ID, "好工艺")
	// 第二份工程用的工艺，稍后停用。
	bad := f.process(t, f.procRoot.ID, "停用工艺")
	// 源文件夹，按名字先后复制。
	src := f.folder(t, f.projRoot.ID, "源夹")
	// 目标文件夹。
	dest := f.folder(t, f.projRoot.ID, "目标夹")
	// 排在前面的能复制成。
	f.project(t, src.ID, "1工程", good.ID)
	// 排在后面的会因工艺停用失败。
	f.project(t, src.ID, "2工程", bad.ID)
	// 停用第二条工艺。
	if _, err := f.svc.DisableAsset(ctx, f.tok, bad.ID, bad.Revision); err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	// 记下复制前的数量。
	before := f.counts(t)
	// 整夹复制应因工艺不可用被拒。
	if _, err := f.svc.CopyFSNode(ctx, f.tok, src.ID, dest.ID); !errors.Is(err, domain.ErrAssetNotAvailable) {
		// 带上原因停测。
		t.Fatalf("copy folder: %v", err)
	}
	// 资产和两棵树都应原样。
	if after := f.counts(t); after != before {
		// 带上原因停测。
		t.Fatalf("left behind: %v -> %v", before, after)
	}
}

// 复制途中请求断开：已建的文件夹和工艺副本仍要回收干净。
func TestCopyFSFolderRecyclesAfterCancel(t *testing.T) {
	// 起库登录。
	f := newCopyFSFixture(t)
	// 工程用的普通工艺。
	proc := f.process(t, f.procRoot.ID, "普通工艺")
	// 源文件夹。
	src := f.folder(t, f.projRoot.ID, "源夹")
	// 目标文件夹。
	dest := f.folder(t, f.projRoot.ID, "目标夹")
	// 夹里放一份工程。
	f.project(t, src.ID, "工程", proc.ID)
	// 记下复制前的数量。
	before := f.counts(t)
	// 占住工程发号行，工艺副本落库后会卡在落工程上。
	hold := f.h.DB.Begin()
	// 用例怎么结束都放开占锁。
	defer hold.Rollback()
	// 占不住就停。
	if err := hold.Exec("SELECT next_n FROM asset_code_seq WHERE kind = 'project' FOR UPDATE").Error; err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	// 模拟会断开的请求。
	ctx, cancel := context.WithCancel(context.Background())
	// 收尾时一定取消。
	defer cancel()
	// 复制那一路的结果。
	done := make(chan error, 1)
	// 另起一路复制。
	go func() {
		// 错误交回主协程。
		_, err := f.svc.CopyFSNode(ctx, f.tok, src.ID, dest.ID)
		// 把结果交回去。
		done <- err
	}()
	// 最多等十秒。
	deadline := time.Now().Add(10 * time.Second)
	// 等到复制卡在发号上。
	for {
		// 准备接住等锁的会话数。
		var n int64
		// 只数本测试库的。
		if err := f.h.DB.Raw("SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'").Scan(&n).Error; err != nil {
			// 带上原因停测。
			t.Fatal(err)
		}
		// 卡住了就往下走。
		if n > 0 {
			break
		}
		// 一直没卡住说明前提不成立。
		if time.Now().After(deadline) {
			// 带上原因停测。
			t.Fatal("copy never waited on project code")
		}
		// 稍等再看。
		time.Sleep(20 * time.Millisecond)
	}
	// 这时工艺副本必须已经落库，否则没验到回收。
	if mid := f.counts(t); mid[0] != before[0]+1 {
		// 带上原因停测。
		t.Fatalf("process copy not there yet: %v -> %v", before, mid)
	}
	// 断开请求。
	cancel()
	// 复制应失败。
	if err := <-done; err == nil {
		// 带上原因停测。
		t.Fatal("copy should fail after cancel")
	}
	// 资产和两棵树都应原样。
	if after := f.counts(t); after != before {
		// 带上原因停测。
		t.Fatalf("left behind: %v -> %v", before, after)
	}
}

// 工艺在子文件夹里：复制工程后工艺副本也在那个文件夹，名字不变。
func TestCopyProjectKeepsProcessFolder(t *testing.T) {
	// 准备本测上下文。
	ctx := context.Background()
	// 起库登录。
	f := newCopyFSFixture(t)
	// 工艺所在的子文件夹。
	sub := f.folder(t, f.procRoot.ID, "子夹")
	// 子夹里的工艺。
	proc := f.process(t, sub.ID, "平焊")
	// 钉着它的工程。
	proj := f.project(t, f.projRoot.ID, "工程", proc.ID)
	// 连着复制两次，两份副本都该在子夹里。
	for _, name := range []string{"副本一", "副本二"} {
		// 走单件复制入口。
		got, err := f.svc.CopyAsset(ctx, f.tok, proj.ID, name)
		// 复制失败或依赖不对就停。
		if err != nil || len(got.Deps) != 1 || got.Deps[0].ID == proc.ID {
			// 带上原因停测。
			t.Fatalf("copy %+v %v", got, err)
		}
		// 找工艺副本的文件节点。
		file, err := f.svc.Store().FSFileByAsset(ctx, got.Deps[0].ID)
		// 不在源工艺的文件夹就不对。
		if err != nil || file.ParentID == nil || *file.ParentID != sub.ID {
			// 带上原因停测。
			t.Fatalf("process copy placed at %+v %v", file, err)
		}
		// 读工艺副本，名字应和源一样。
		p, err := f.svc.GetAsset(ctx, f.tok, got.Deps[0].ID)
		// 名字变了就不对。
		if err != nil || p.Name != "平焊" {
			// 带上原因停测。
			t.Fatalf("process copy %+v %v", p, err)
		}
	}
}

// 改名撞名后节点名停在旧名：复制单个文件和整夹都要用资产现在的名字。
func TestCopyFSUsesAssetName(t *testing.T) {
	// 准备本测上下文。
	ctx := context.Background()
	// 起库登录。
	f := newCopyFSFixture(t)
	// 源文件夹。
	src := f.folder(t, f.procRoot.ID, "源夹")
	// 目标文件夹。
	dest := f.folder(t, f.procRoot.ID, "目标夹")
	// 稍后改名的那条。
	a := f.process(t, src.ID, "平焊")
	// 占着新名字的那条。
	b := f.process(t, src.ID, "立焊")
	// 改成同名，节点名会停在旧名。
	if _, err := f.svc.RenameAsset(ctx, f.tok, a.ID, a.Revision, "立焊"); err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	// 取它的文件节点。
	file, err := f.svc.Store().FSFileByAsset(ctx, a.ID)
	// 节点名没停在旧名说明前提变了。
	if err != nil || file.Name != "平焊" {
		// 带上原因停测。
		t.Fatalf("node %+v %v", file, err)
	}
	// 把这个文件复制到目标夹。
	dup, err := f.svc.CopyFSNode(ctx, f.tok, file.ID, dest.ID)
	// 副本该叫现在的名字。
	if err != nil || dup.Name != "立焊" {
		// 带上原因停测。
		t.Fatalf("file copy %+v %v", dup, err)
	}
	// 删掉占名的那条，整夹里只剩改过名的。
	if err := f.svc.DeleteAsset(ctx, f.tok, b.ID); err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	// 整夹复制过去。
	folder, err := f.svc.CopyFSNode(ctx, f.tok, src.ID, dest.ID)
	// 复制失败就停。
	if err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	// 看新夹里的文件。
	kids, err := f.svc.Store().ListFSChildren(ctx, folder.ID)
	// 应只有一份，叫现在的名字。
	if err != nil || len(kids) != 1 || kids[0].Name != "立焊" {
		// 带上原因停测。
		t.Fatalf("folder copy %+v %v", kids, err)
	}
}

// 资产落库后允许审计写不上：刚建的工艺副本或工程草稿都要删掉，不能接口报失败却留下残件。
func TestCopyProjectRecyclesWhenAuditFails(t *testing.T) {
	// 分别断在工艺副本和工程草稿的审计上。
	for _, kind := range []string{store.KindProcess, store.KindProject} {
		// 每种断法各起一套库。
		t.Run(kind, func(t *testing.T) {
			// 起库登录。
			f := newCopyFSFixture(t)
			// 工程用的普通工艺。
			proc := f.process(t, f.procRoot.ID, "普通工艺")
			// 被复制的工程。
			proj := f.project(t, f.projRoot.ID, "工程", proc.ID)
			// 记下复制前的数量。
			before := f.counts(t)
			// 这一种资产多出一条之后，新建审计就写不进去。
			for _, q := range []string{
				// 多出一条后，新建审计一律报错。
				`CREATE FUNCTION fail_create_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.action = 'create_asset' AND (SELECT count(*) FROM assets WHERE kind = '` + kind + `') > 1 THEN RAISE EXCEPTION 'audit down'; END IF; RETURN NEW; END $$`,
				`CREATE TRIGGER fail_create_audit BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION fail_create_audit()`,
			} {
				// 触发器装不上就验不了。
				if err := f.h.DB.Exec(q).Error; err != nil {
					// 带上原因停测。
					t.Fatal(err)
				}
			}
			// 审计写不上，复制应失败。
			if _, err := f.svc.CopyAsset(context.Background(), f.tok, proj.ID, "副本"); err == nil {
				// 带上原因停测。
				t.Fatal("copy should fail when audit fails")
			}
			// 资产和两棵树都应原样。
			if after := f.counts(t); after != before {
				// 带上原因停测。
				t.Fatalf("left behind: %v -> %v", before, after)
			}
		})
	}
}
