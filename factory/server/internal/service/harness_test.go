// 验收厂内应用服务，不连 WAN 库。
package service_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"wmesh/factory/internal/platform/assetcode"
	"wmesh/factory/internal/platform/id"
	"wmesh/factory/internal/platform/secret"
	"wmesh/factory/internal/platform/testpg"
	"wmesh/factory/internal/service"
	"wmesh/factory/internal/store"
)

// 建厂夹具带回的厂编号和超管。
type Seeded struct {
	ID uuid.UUID // 本厂稳定身份
	// 首个超管的账号编号，用来核对是谁建的厂。
	SuperAdminID uuid.UUID
}

// 隔离厂库夹具，只连本厂测试库。
type Harness struct {
	// 当前这条测试，失败时从这里报出去。
	t *testing.T
	// 管理库连接，用来给每座厂另开库。
	admin *gorm.DB
	// 已建厂编号到厂服务的对照。
	factories map[uuid.UUID]*service.Service
	// 最近建的那座厂的库，用例要占锁时直接用。
	DB *gorm.DB
}

// 拉起每座厂独立的测试库，库起不来就没法验收。
func New(t *testing.T) *Harness {
	// 标成辅助步骤，失败时行号指向真正的用例。
	t.Helper()
	// 交回夹具，库没打开则这座厂测不起来。
	return &Harness{t: t, admin: testpg.Open(t), factories: map[uuid.UUID]*service.Service{}}
}

// 建一座厂并写下超管，失败则这条用例没有厂。
func (h *Harness) Provision(ctx context.Context, saLogin, saDisplay string) (Seeded, *service.Service, error) {
	// 新取一个编号，撞号会让两条记录分不清。
	facID := id.New()
	// 另开一座空库，失败说明管理库不允许建库。
	_, dsn := testpg.CreateDB(h.t, h.admin, "wmesh_fac")
	// 迁好库并装上厂服务，失败说明库还不能用。
	h.DB = testpg.OpenMigrated(h.t, dsn)
	// 服务和用例共用这块库。
	svc := service.NewService(store.Open(h.DB, facID))
	// 夹具不连 WAN，自签一把租约才能写厂库正文。
	if err := svc.Store().GrantLocalLease(ctx); err != nil {
		return Seeded{}, nil, err
	}
	// 按序号编工厂短码，失败说明序号越界。
	short, err := assetcode.FormatFactory(int64(len(h.factories) + 1))
	// 编短码失败就把错误交回，避免留下半成品。
	if err != nil {
		return Seeded{}, nil, err
	}
	// 写工厂短码失败就把错误交回，避免留下半成品。
	if err := svc.Store().PutFactoryShortCode(ctx, short); err != nil {
		return Seeded{}, nil, err
	}
	// 写入首个超管，口令先用默认口令，失败说明厂库还不能开张。
	acc, err := svc.AcceptEnrollment(ctx, id.New(), saLogin, saDisplay, personPass(saLogin))
	// 写首个超管失败就把错误交回，避免留下半成品。
	if err != nil {
		return Seeded{}, nil, err
	}
	// 记下这座厂的服务，后面按编号还要取回。
	h.factories[facID] = svc
	return Seeded{ID: facID, SuperAdminID: acc.ID}, svc, nil
}

// seedPass 把建厂夹具里超管的默认口令改成测试口令。
func seedPass(ctx context.Context, fac *service.Service, login, pass string) error {
	// 先用默认口令登录，拿会话去改口令。
	tok, err := fac.Login(ctx, login, personPass(login))
	// 登录不上就交回，后面没法改口令。
	if err != nil {
		return err
	}
	// 本来就是默认口令就不必再改。
	if pass == personPass(login) {
		return nil
	}
	// 改成测试口令，失败交回给用例；测试口令可能短于 8 位，绕过长度口径直接落哈希。
	return setTestPass(ctx, fac, tok, pass)
}

// setTestPass 把本次会话的人改成测试口令；夹具口令不受 8 位口径约束，只在测试里用。
func setTestPass(ctx context.Context, fac *service.Service, tok, pass string) error {
	// 按会话认出是谁，会话失效就交回。
	acc, err := fac.RequireActive(ctx, tok)
	// 会话认不出就交回，后面没法改口令。
	if err != nil {
		return err
	}
	// 测试口令只存哈希，和正式改密一样。
	hash, err := secret.HashPassword(pass)
	// 摘要失败就交回给用例。
	if err != nil {
		return err
	}
	// 换口令并保住本次会话，其它会话作废。
	return fac.Store().ReplacePasswordKeepSession(ctx, acc.ID, hash, secret.TokenHash(tok))
}

// 按编号取回已建的厂服务，没有则说明没建过。
func (h *Harness) Factory(id uuid.UUID) *service.Service {
	// 按编号取出厂服务，取不到说明这座厂没建。
	svc, ok := h.factories[id]
	// 取不到就停，说明上一笔没有建起来。
	if !ok {
		// 断言没通过就停，结果和这条用例的预期不一致。
		h.t.Fatalf("factory %s not provisioned", id)
	}
	return svc
}

// 按登录名算出默认口令，第一次登录要用它。
func personPass(login string) string {
	// 交回该登录名的默认口令，供第一次登录使用。
	return secret.DefaultPersonPassword(login)
}

// mustAdoptPassword 用厂内默认密码登录后改成测试用密码，返回新会话。
func mustAdoptPassword(t *testing.T, ctx context.Context, fac *service.Service, login, pass string) string {
	// 标成辅助步骤，失败时行号指向真正的用例。
	t.Helper()
	// 登录换取会话令牌，失败说明口令或状态不对。
	tok, err := fac.Login(ctx, login, personPass(login))
	// 登录失败就停，否则后面没有可靠结果。
	if err != nil {
		// 断言没通过就停，结果和这条用例的预期不一致。
		t.Fatalf("login default %s: %v", login, err)
	}
	// 已经是默认口令就直接交回，不必再改一次密。
	if pass == personPass(login) {
		return tok
	}
	// 改口令失败就停，否则后面没有可靠结果；测试口令绕过 8 位口径。
	if err := setTestPass(ctx, fac, tok, pass); err != nil {
		// 断言没通过就停，结果和这条用例的预期不一致。
		t.Fatalf("set pass %s: %v", login, err)
	}
	// 登录换取会话令牌，失败说明口令或状态不对。
	tok, err = fac.Login(ctx, login, pass)
	// 登录失败就停，否则后面没有可靠结果。
	if err != nil {
		// 断言没通过就停，结果和这条用例的预期不一致。
		t.Fatalf("login new %s: %v", login, err)
	}
	return tok
}

// mustClientShortCode 绑一台焊机并登记短码，示教器自带的 C 段号才会被认。
func mustClientShortCode(t *testing.T, ctx context.Context, fac *service.Service, code string) uuid.UUID {
	// 标成辅助步骤，失败时行号指向真正的用例。
	t.Helper()
	// 新取一个设备身份，免得和别的焊机撞上。
	cid := id.New()
	// 接下绑定失败就停，没有设备就没法登记短码。
	if _, err := fac.AcceptBinding(ctx, cid, "焊机", nil, 1); err != nil {
		// 把绑定的错误打出来并停住。
		t.Fatalf("bind client: %v", err)
	}
	// 登记短码失败就停，后面的 C 段号会被拒。
	if err := fac.Store().PutClientShortCode(ctx, cid, code); err != nil {
		// 把登记短码的错误打出来并停住。
		t.Fatalf("client short code: %v", err)
	}
	return cid
}
