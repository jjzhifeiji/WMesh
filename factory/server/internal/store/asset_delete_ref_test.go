// 删工艺与工程新绑它并发：删除锁行复查引用，绑依赖共享锁后核缺失，不留悬空依赖。
package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"wmesh/factory/internal/platform/digest"
	"wmesh/factory/internal/platform/domain"
	"wmesh/factory/internal/platform/id"
	"wmesh/factory/internal/store"
)

// 验绑依赖的事务先锁住工艺，并发删除要等它提交，之后复查引用被拒。
func TestFactoryDeleteWaitsForBindThenReferenced(t *testing.T) {
	// 夹具不用取消，这一段测完就丢掉。
	ctx := context.Background()
	// 建厂库并备好工艺和工程。
	f := newWeldFixture(t)
	// 开一笔占锁事务，让绑依赖停在锁住工艺之后。
	hold := f.db.Begin()
	// 用例中途失败也放开占锁，免得别的协程挂死。
	defer hold.Rollback()
	// 占住起点工程行，改依赖会在写行时停下。
	if err := hold.Exec("SELECT id FROM assets WHERE id = ? FOR UPDATE", f.project.ID).Error; err != nil {
		// 带上原因停测。
		t.Fatalf("hold project: %v", err)
	}
	// 改依赖那一路的结果。
	bindDone := make(chan error, 1)
	// 给起点工程绑这条工艺，共享锁住工艺后卡在写行上。
	go func() {
		// 按当前修订把工艺绑上，错误交回主协程。
		_, err := f.s.UpdateGovernedAsset(context.Background(), f.project.ID, f.project.Revision, bindTo(f.project, f.project.Name, weldPin(f.process)))
		// 把这一路的结果交回去。
		bindDone <- err
	}()
	// 绑依赖卡在占锁事务上，说明已共享锁住工艺。
	waitWeldLockWaiters(t, f.db, 1)
	// 删除那一路的结果。
	deleteDone := make(chan error, 1)
	// 这时去删工艺，应该等绑依赖提交；修订没变也不能放行。
	go func() {
		// 带当前修订删，错误交回主协程。
		deleteDone <- f.s.DeleteGovernedAssetAt(context.Background(), f.process.ID, f.process.Revision)
	}()
	// 删除也卡住，说明锁行和共享锁互斥。
	waitWeldLockWaiters(t, f.db, 2)
	// 放开占锁，让绑依赖提交。
	if err := hold.Commit().Error; err != nil {
		// 带上原因停测。
		t.Fatalf("commit hold: %v", err)
	}
	// 绑依赖那一路应成功。
	if err := <-bindDone; err != nil {
		// 带上原因停测。
		t.Fatalf("bind: %v", err)
	}
	// 删除复查时已看到工程钉着它，应被拒。
	if err := <-deleteDone; !errors.Is(err, domain.ErrReferenced) {
		// 带上原因停测。
		t.Fatalf("delete after bind: %v", err)
	}
	// 工艺和它的文件节点都必须还在。
	if _, err := f.s.GovernedAssetMetaByID(ctx, f.process.ID); err != nil {
		// 带上原因停测。
		t.Fatalf("process gone: %v", err)
	}
	// 文件节点没被单独删掉。
	if _, err := f.s.FSFileByAsset(ctx, f.process.ID); err != nil {
		// 带上原因停测。
		t.Fatalf("file node gone: %v", err)
	}
}

// 验删除事务先锁住工艺，并发绑依赖要等它提交，之后因依赖已删被拒。
func TestFactoryBindWaitsForDeleteThenDependencyMissing(t *testing.T) {
	// 夹具不用取消，这一段测完就丢掉。
	ctx := context.Background()
	// 建厂库并备好工艺和工程。
	f := newWeldFixture(t)
	// 开一笔占锁事务，让删除停在锁住工艺之后。
	hold := f.db.Begin()
	// 用例中途失败也放开占锁，免得别的协程挂死。
	defer hold.Rollback()
	// 占住工艺的文件节点，删除会在删节点时停下。
	if err := hold.Exec("SELECT id FROM asset_fs_nodes WHERE asset_id = ? FOR UPDATE", f.process.ID).Error; err != nil {
		// 带上原因停测。
		t.Fatalf("hold fs node: %v", err)
	}
	// 删除那一路的结果。
	deleteDone := make(chan error, 1)
	// 删工艺，锁行复查后卡在删节点上。
	go func() {
		// 错误交回主协程。
		deleteDone <- f.s.DeleteGovernedAsset(context.Background(), f.process.ID)
	}()
	// 删除卡在占锁事务上，说明已锁住工艺。
	waitWeldLockWaiters(t, f.db, 1)
	// 改依赖那一路的结果。
	bindDone := make(chan error, 1)
	// 给起点工程绑这条工艺，应等删除提交。
	go func() {
		// 按当前修订把工艺绑上，错误交回主协程。
		_, err := f.s.UpdateGovernedAsset(context.Background(), f.project.ID, f.project.Revision, bindTo(f.project, f.project.Name, weldPin(f.process)))
		// 把这一路的结果交回去。
		bindDone <- err
	}()
	// 绑依赖也卡住，说明共享锁在等删除。
	waitWeldLockWaiters(t, f.db, 2)
	// 撤掉占锁，让删除做完。
	if err := hold.Rollback().Error; err != nil {
		// 带上原因停测。
		t.Fatalf("rollback hold: %v", err)
	}
	// 删除那一路应成功。
	if err := <-deleteDone; err != nil {
		// 带上原因停测。
		t.Fatalf("delete: %v", err)
	}
	// 绑依赖那一路应因依赖已删被拒。
	if err := <-bindDone; !errors.Is(err, domain.ErrAssetDependency) {
		// 带上原因停测。
		t.Fatalf("bind after delete: %v", err)
	}
	// 再读起点工程，依赖和修订都不该变。
	j, err := f.s.GovernedAssetMetaByID(ctx, f.project.ID)
	// 读失败、修订变了或带上了依赖都不对。
	if err != nil || j.Revision != f.project.Revision || len(j.Deps) != 0 {
		// 带上原因停测。
		t.Fatalf("project after refused bind: %+v %v", j, err)
	}
}

// 验新钉平台副本（含多修订、已撤回）放行；混进一条哪都没有的身份就拒绝。
func TestFactoryBindAcceptsReplicaRejectsUnknown(t *testing.T) {
	// 夹具不用取消，这一段测完就丢掉。
	ctx := context.Background()
	// 建厂库并备好工艺和工程。
	f := newWeldFixture(t)
	// 平台副本的正文。
	body := []byte(`{"current":90}`)
	// 副本身份来自云端。
	rep := store.AssetReplica{
		ID: id.New(), Revision: 1, Kind: store.KindProcess, Level: store.AssetLevelPlatform, Name: "平台焊",
		Code: "GY-W-000001", Status: store.AssetAvailable, Copyable: true, Content: body, Digest: digest.Sum(body),
	}
	// 同一身份收两个修订，不能被数成两件。
	for rev := int64(1); rev <= 2; rev++ {
		// 换成这一次的修订。
		rep.Revision = rev
		// 收不进就停。
		if _, err := f.s.InsertReplica(ctx, rep); err != nil {
			// 带上原因停测。
			t.Fatal(err)
		}
	}
	// 云端撤回这条。
	if _, err := f.s.RetractReplicas(ctx, rep.ID); err != nil {
		// 带上原因停测。
		t.Fatal(err)
	}
	// 钉副本的那条依赖。
	repDep := store.AssetDep{ID: rep.ID, Revision: 2, Digest: rep.Digest}
	// 哪都没有的身份混在里面应被拒。
	ghost := store.AssetDep{ID: uuid.New(), Revision: 1, Digest: rep.Digest}
	// 本厂工艺、副本、不存在的三条一起钉。
	if _, err := f.s.UpdateGovernedAsset(ctx, f.project.ID, f.project.Revision, bindTo(f.project, f.project.Name, weldPin(f.process), repDep, ghost)); !errors.Is(err, domain.ErrAssetDependency) {
		// 带上原因停测。
		t.Fatalf("bind unknown: %v", err)
	}
	// 去掉不存在的那条就该放行。
	if _, err := f.s.UpdateGovernedAsset(ctx, f.project.ID, f.project.Revision, bindTo(f.project, f.project.Name, weldPin(f.process), repDep)); err != nil {
		// 带上原因停测。
		t.Fatalf("bind replica: %v", err)
	}
}
