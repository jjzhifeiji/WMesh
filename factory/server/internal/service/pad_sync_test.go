// 示教器清单与拉包按登录人裁：别人的个人级不给，钉住的也不给。
package service_test

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"wmesh/factory/internal/platform/audit"
	"wmesh/factory/internal/platform/contentcrypt"
	"wmesh/factory/internal/platform/digest"
	"wmesh/factory/internal/platform/domain"
	"wmesh/factory/internal/platform/id"
	"wmesh/factory/internal/platform/testpg"
	factory "wmesh/factory/internal/service"
	"wmesh/factory/internal/store"
)

// 示教器清单应是厂端列表去掉别人的个人级，别人的个人工程也拉不到。
func TestPadInboxTrimsOthersPersonal(t *testing.T) {
	// 准备无取消的上下文，后面每次调用都挂在上面。
	ctx := context.Background()
	// 拉起隔离厂库，起不来说明测试库还没就绪。
	h := New(t)
	// 建厂并签发超管激活码，失败则没有厂可测。
	_, fac, err := h.Provision(ctx, "sa", "超管")
	// 建厂失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建厂的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 开通失败就停，否则后面没有可靠结果。
	if err := seedPass(ctx, fac, "sa", "sa-pass"); err != nil {
		// 把开通的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 登录并取出令牌，失败说明账号没有开通成功。
	sa := mustLogin(t, ctx, fac, "sa", "sa-pass")
	// 建管理员，厂级工艺工程由它起草发布。
	pe := mustCreateRole(t, ctx, fac, sa, "pe", "pe-pass", factory.RoleOrgAdmin)
	// 建人并授好角色，失败说明后面没有账号可用。
	_ = mustCreateRole(t, ctx, fac, sa, "op", "op-pass", factory.RoleOperator)

	// 不指定文件夹，后面新建资产都挂在对应树根。
	direct := factory.WorkContext{}
	// 新建一份厂级工艺，失败说明起草入口坏了。
	draftProc, err := fac.CreateFactoryProcess(ctx, pe.tok, direct, "草稿工艺", []byte(`{"current":1}`))
	// 建工艺失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建工艺的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 新建一份厂级工艺，失败说明起草入口坏了。
	proc, err := fac.CreateFactoryProcess(ctx, pe.tok, direct, "工艺", []byte(`{"current":180}`))
	// 建工艺失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建工艺的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 发布当前修订，失败说明状态不允许发布。
	proc, err = fac.PublishAsset(ctx, pe.tok, proc.ID, proc.Revision)
	// 发布失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把发布的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 把编号打成文本，方便和路径或正文比对。
	body := []byte(`[{"name":"w","processId":"` + proc.ID.String() + `"}]`)
	// 新建一份厂级工程，失败说明起草入口坏了。
	proj, err := fac.CreateFactoryProject(ctx, pe.tok, direct, "工程", body, nil)
	// 建工程失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建工程的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 发布当前修订，失败说明状态不允许发布。
	proj, err = fac.PublishAsset(ctx, pe.tok, proj.ID, proj.Revision)
	// 发布失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把发布的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 新建一份厂级工程，失败说明起草入口坏了。
	draftProj, err := fac.CreateFactoryProject(ctx, pe.tok, direct, "草稿工程", body, nil)
	// 建工程失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建工程的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 新建一份个人工程，失败说明个人入口被拒。
	mine, err := fac.CreatePersonalProject(ctx, pe.tok, direct, "个人工程", body, nil)
	// 建个人工程失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建个人工程的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 发布当前修订，失败说明状态不允许发布。
	mine, err = fac.PublishAsset(ctx, pe.tok, mine.ID, mine.Revision)
	// 发布失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把发布的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}

	// 用平板登录厂服，失败说明账号没有对上。
	sess, err := fac.LoginPad(ctx, "op", "op-pass")
	// 平板登录失败或条数不对就停，说明没达预期。
	if err != nil || len(sess.UnwrapKey) != 32 || len(sess.Devices) != 0 {
		// 断言没通过就停，结果和这条用例的预期不一致。
		t.Fatalf("pad keys %+v %v", sess, err)
	}
	// 列出可见资产，失败说明会话或范围不对。
	listed, err := fac.ListAssets(ctx, sess.Token, "")
	// 列资产失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把列资产的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 网页列表也不列别人的个人级，个人级只给创建人和超管看。
	if padSyncListHas(listed, mine.ID) {
		// 网页列表里出现了别人的个人级，说明可见口径放宽了。
		t.Fatalf("factory list leaked personal meta %+v", listed)
	}
	// 拉平板收件箱，失败说明会话失效或名单空。
	box, err := fac.PadClientInbox(ctx, sess.Token)
	// 拉收件箱失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把拉收件箱的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 厂端列表去掉别人的个人级，就是示教器该拿到的清单。
	want := padSyncTrim(listed, sess.Account.ID)
	// 条数应和裁过的列表一致，多了说明别人的个人级漏出去了。
	if len(box.Closures) != len(want) {
		// 断言没通过就停，清单条数和裁过的列表不一致。
		t.Fatalf("pad %d want %d", len(box.Closures), len(want))
	}
	// 逐条按位比对，清单应与厂端列表同序。
	for i, a := range want {
		// 同一位应是同一份资产，对不上说明裁剪或顺序写偏了。
		if box.Closures[i].AssetID != a.ID {
			// 断言没通过就停，清单和裁过的列表不一致。
			t.Fatalf("pad[%d] %s want %s %s", i, box.Closures[i].AssetID, a.Kind, a.Name)
		}
	}
	// 草稿仍应在清单里，缺了说明裁多了。
	if !padInboxHas(box, draftProc.ID) || !padInboxHas(box, draftProj.ID) {
		// 草稿被裁掉了，说明裁剪误伤了厂级。
		t.Fatalf("draft %+v", box.Closures)
	}
	// 别人的个人工程不应进清单，进了说明没按登录人裁。
	if padInboxHas(box, mine.ID) {
		// 个人稿漏给了别人，说明归属没保住。
		t.Fatalf("others personal leaked %+v", box.Closures)
	}

	// 平板拉取这份组包，失败说明没收进收件箱。
	gotProc, err := fac.PadPullClientClosure(ctx, sess.Token, proc.ID)
	// 认信封失败或结果不符就停，说明没达预期。
	if err != nil || !contentcrypt.IsEnvelope(gotProc.Wrap) || gotProc.Snapshot.Kind != factory.KindProcess {
		// 断言没通过就停，结果和这条用例的预期不一致。
		t.Fatalf("process pull %+v %v", gotProc, err)
	}
	// 打开传输信封，失败说明密钥或摘要不对。
	opened, err := factory.OpenTransit(fac.Store().FactoryID(), sess.Account.ID, sess.UnwrapKey, gotProc)
	// 拆信封失败或条数不对就停，说明没达预期。
	if err != nil || len(opened.Members) != 1 {
		// 断言没通过就停，结果和这条用例的预期不一致。
		t.Fatalf("person key open %+v %v", opened, err)
	}
	// 平板拉取这份组包，失败说明没收进收件箱。
	gotDraft, err := fac.PadPullClientClosure(ctx, sess.Token, draftProj.ID)
	// 平板拉包失败或条数不对就停，说明没达预期。
	if err != nil || gotDraft.Snapshot.Kind != factory.KindProject || len(gotDraft.Snapshot.Members) != 1 {
		// 草稿工程拉不到或成员不止根，说明组包口径变了。
		t.Fatalf("draft pull %+v %v", gotDraft, err)
	}
	// 工程根也要过站加封：Wrap 和成员正文都得是信封，明文即漏。
	if !contentcrypt.IsEnvelope(gotDraft.Wrap) || !contentcrypt.IsEnvelope(gotDraft.Snapshot.Members[0].Content) {
		// 工程正文或过站钥以明文下发，同网段抓包就能看到。
		t.Fatalf("project must be sealed %+v", gotDraft)
	}
	// 用登录人钥解开工程过站包，和示教器解包同一套 AAD。
	openedDraft, err := factory.OpenTransit(fac.Store().FactoryID(), sess.Account.ID, sess.UnwrapKey, gotDraft)
	// 解不开或条数不对，说明封包钥或 AAD 与示教器对不上。
	if err != nil || len(openedDraft.Members) != 1 {
		// 示教器按登录人钥解不开工程，拉下来也用不了。
		t.Fatalf("project open %+v %v", openedDraft, err)
	}
	// 解出的正文里应能对上工艺引用，对不上说明封错了内容。
	if !bytes.Contains(openedDraft.Members[0].Content, []byte(proc.ID.String())) {
		// 工程正文没解回原样，焊道引用的工艺找不到。
		t.Fatalf("project missing processId %s", openedDraft.Members[0].Content)
	}
	// 拉别人的个人工程应按找不到拒绝，与清单同一套裁剪。
	if _, err := fac.PadPullClientClosure(ctx, sess.Token, mine.ID); !errors.Is(err, domain.ErrNotFound) {
		// 拉到了或错因不对，说明拉包绕过了清单裁剪。
		t.Fatalf("others personal pull %v", err)
	}
	// 拉出审计流水，核对拒绝有没有记账。
	rows, err := fac.ListAudit(ctx)
	// 拉审计失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把拉审计的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 应记下这人拉这份被拒，缺了说明拒绝没留痕。
	if !padSyncDenied(rows, sess.Account.ID, mine.ID) {
		// 审计里没有这条拒绝，说明越权尝试没记账。
		t.Fatalf("pad_pull deny audit missing %s", audit.Dump(rows))
	}

	// 创建人用平板登录，自己的个人工程应照常拿到。
	peSess := padSyncLogin(t, ctx, fac, "pe", "pe-pass")
	// 拉创建人的清单，失败则后面无从比对。
	peBox := padSyncInbox(t, ctx, fac, peSess.Token)
	// 创建人的清单里应有自己的个人工程，没有说明裁多了。
	if !padInboxHas(peBox, mine.ID) {
		// 本人的个人工程被裁掉，说明归属判断写反了。
		t.Fatalf("own personal missing %+v", peBox.Closures)
	}
	// 创建人拉自己的个人工程，应当成功。
	gotMine, err := fac.PadPullClientClosure(ctx, peSess.Token, mine.ID)
	// 平板拉包失败或结果不符就停，说明没达预期。
	if err != nil || gotMine.Snapshot.AssetID != mine.ID {
		// 本人拉不到自己的个人工程，说明裁剪误伤了本人。
		t.Fatalf("own personal pull %+v %v", gotMine, err)
	}

	// 改策略失败就停，否则后面没有可靠结果。
	if _, err := fac.SetClientPolicy(ctx, sa, factory.ClientPolicy{
		// 写上缓存条数和范围，策略没生效则端上仍是旧值。
		MaxCachedProjects: 2, CacheScope: factory.CacheScopeCurrent, PersistUnwrapKey: false, KeyTTLSeconds: 0, EncryptPouch: true,
	}); err != nil {
		t.Fatal(err)
	}
	// 拉平板收件箱，失败说明会话失效或名单空。
	again, err := fac.PadClientInbox(ctx, sess.Token)
	// 拉收件箱失败或结果不符就停，说明没达预期。
	if err != nil || !padInboxHas(again, proj.ID) || !padInboxHas(again, proc.ID) {
		// 范围和预期不一致，说明该裁的工程还在。
		t.Fatalf("current scope pad %+v %v", again, err)
	}
}

// 厂级工程钉住别人的个人工艺：示教器只给工程和引用，不给那份工艺。
func TestPadPinnedPersonalProcess(t *testing.T) {
	// 准备无取消的上下文，后面每次调用都挂在上面。
	ctx := context.Background()
	// 拉起隔离厂库，起不来说明测试库还没就绪。
	h := New(t)
	// 建厂并签发超管激活码，失败则没有厂可测。
	_, fac, err := h.Provision(ctx, "sa", "超管")
	// 建厂失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建厂的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 开通失败就停，否则后面没有可靠结果。
	if err := seedPass(ctx, fac, "sa", "sa-pass"); err != nil {
		// 把开通的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 登录并取出令牌，失败说明账号没有开通成功。
	sa := mustLogin(t, ctx, fac, "sa", "sa-pass")
	// 建个人工艺的创建人，整厂操作员。
	pe := mustCreateRole(t, ctx, fac, sa, "pe", "pe-pass", factory.RoleOperator)
	// 另一位整厂操作员，用来在示教器上试拉。
	_ = mustCreateRole(t, ctx, fac, sa, "op", "op-pass", factory.RoleOperator)
	// 整厂组织管理员，示教器上也不该拿到别人的个人级。
	_ = mustCreateRole(t, ctx, fac, sa, "oa", "oa-pass", factory.RoleOrgAdmin)

	// 不指定文件夹，后面新建资产都挂在对应树根。
	direct := factory.WorkContext{}
	// pe 新建一份个人工艺，失败说明个人入口被拒。
	pinned, err := fac.CreatePersonalProcess(ctx, pe.tok, direct, "个人工艺", []byte(`{"current":160}`))
	// 建个人工艺失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建个人工艺的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 发布当前修订，可用后才能被厂级工程钉住。
	pinned, err = fac.PublishAsset(ctx, pe.tok, pinned.ID, pinned.Revision)
	// 发布失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把发布的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 工程正文引用这份个人工艺，建工程时据此钉依赖。
	body := []byte(`[{"name":"w","processId":"` + pinned.ID.String() + `"}]`)
	// 保存入口已不留个人工艺（D-101），这里验的是修复前留下的存量：直接落库造一份钉着 pe 个人工艺的厂级工程。
	proj, err := fac.Store().InsertGovernedAssetInto(ctx, factory.Asset{
		Kind: factory.KindProject, Level: factory.AssetLevelFactory, Name: "钉个人工艺的工程", Status: factory.AssetAvailable, Copyable: true, WeldKind: "single",
		Content: body, Digest: digest.Sum(body), CreatorID: pe.acc.ID,
		Deps: []factory.AssetDep{{ID: pinned.ID, Revision: pinned.Revision, Digest: pinned.Digest}},
	}, uuid.Nil, false)
	// 建工程失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建工程的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}

	// op 用平板登录，领人钥和会话。
	opSess := padSyncLogin(t, ctx, fac, "op", "op-pass")
	// 拉 op 的示教器清单。
	opBox := padSyncInbox(t, ctx, fac, opSess.Token)
	// 清单应有厂级工程、没有被钉住的个人工艺。
	if !padInboxHas(opBox, proj.ID) || padInboxHas(opBox, pinned.ID) {
		// 工程缺了或个人工艺漏了，说明钉住被当成了例外。
		t.Fatalf("op inbox %+v", opBox.Closures)
	}
	// op 拉那份个人工艺应按找不到拒绝。
	if _, err := fac.PadPullClientClosure(ctx, opSess.Token, pinned.ID); !errors.Is(err, domain.ErrNotFound) {
		// 拉到了或错因不对，说明钉住开了口子。
		t.Fatalf("op pull pinned %v", err)
	}
	// op 拉厂级工程应成功，工程照常进袋。
	gotProj, err := fac.PadPullClientClosure(ctx, opSess.Token, proj.ID)
	// 拉包失败或成员不止根，说明工程包带了工艺正文。
	if err != nil || gotProj.Snapshot.AssetID != proj.ID || len(gotProj.Snapshot.Members) != 1 {
		// 工程拉不到或成员不对，说明裁剪误伤了厂级工程。
		t.Fatalf("op pull project %+v %v", gotProj, err)
	}
	// 工程正文已过站加封，用 op 的登录人钥解开再看。
	openedProj, err := factory.OpenTransit(fac.Store().FactoryID(), opSess.Account.ID, opSess.UnwrapKey, gotProj)
	// 解不开说明工程没按登录人钥封，示教器也解不开。
	if err != nil || len(openedProj.Members) != 1 {
		// 工程过站包解不开或条数不对，停住本用例。
		t.Fatalf("op open project %+v %v", openedProj, err)
	}
	// 工程正文里只留工艺引用，示教器靠它对上焊道。
	if !bytes.Contains(openedProj.Members[0].Content, []byte(pinned.ID.String())) {
		// 正文里没有工艺引用，说明工程正文不完整。
		t.Fatalf("project missing processId %s", openedProj.Members[0].Content)
	}

	// 组织管理员用平板登录，看示教器上是否仍不给。
	oaSess := padSyncLogin(t, ctx, fac, "oa", "oa-pass")
	// 拉组织管理员的示教器清单。
	oaBox := padSyncInbox(t, ctx, fac, oaSess.Token)
	// 清单应有厂级工程、没有别人的个人工艺。
	if !padInboxHas(oaBox, proj.ID) || padInboxHas(oaBox, pinned.ID) {
		// 管理员拿到了别人的个人级，说明按角色放了行。
		t.Fatalf("oa inbox %+v", oaBox.Closures)
	}
	// 组织管理员拉那份个人工艺也应按找不到拒绝。
	if _, err := fac.PadPullClientClosure(ctx, oaSess.Token, pinned.ID); !errors.Is(err, domain.ErrNotFound) {
		// 拉到了或错因不对，说明管理员成了例外。
		t.Fatalf("oa pull pinned %v", err)
	}

	// 创建人用平板登录，自己的个人工艺应照常拿到。
	peSess := padSyncLogin(t, ctx, fac, "pe", "pe-pass")
	// 拉创建人的示教器清单。
	peBox := padSyncInbox(t, ctx, fac, peSess.Token)
	// 创建人的清单应同时有个人工艺和厂级工程。
	if !padInboxHas(peBox, pinned.ID) || !padInboxHas(peBox, proj.ID) {
		// 本人的个人工艺或厂级工程缺了，说明裁多了。
		t.Fatalf("pe inbox %+v", peBox.Closures)
	}
	// 创建人拉自己的个人工艺，应拿到过站包。
	gotPinned, err := fac.PadPullClientClosure(ctx, peSess.Token, pinned.ID)
	// 拉包失败或身份不符就停，说明本人被误拒。
	if err != nil || gotPinned.Snapshot.AssetID != pinned.ID {
		// 本人拉不到自己的个人工艺，说明裁剪误伤了本人。
		t.Fatalf("pe pull pinned %+v %v", gotPinned, err)
	}
	// 用创建人自己的人钥打开过站包。
	opened, err := factory.OpenTransit(fac.Store().FactoryID(), peSess.Account.ID, peSess.UnwrapKey, gotPinned)
	// 解不开或成员不对，说明过站包没封给本人。
	if err != nil || len(opened.Members) != 1 || opened.Members[0].ID != pinned.ID {
		// 本人解不开自己的工艺，说明封包绑错了人。
		t.Fatalf("pe open pinned %+v %v", opened, err)
	}

	// 拉出审计流水，核对两次越权拉取都记了拒绝。
	rows, err := fac.ListAudit(ctx)
	// 拉审计失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把拉审计的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// op 与组织管理员的拒绝都应留痕。
	if !padSyncDenied(rows, opSess.Account.ID, pinned.ID) || !padSyncDenied(rows, oaSess.Account.ID, pinned.ID) {
		// 审计缺了拒绝，说明越权尝试没记账。
		t.Fatalf("pad_pull deny audit missing %s", audit.Dump(rows))
	}

	// 三人清单里的每一条都应拉得到，免得同步卡在被拒。
	padSyncPullAll(t, ctx, fac, opSess.Token, opBox)
	// 组织管理员清单里的每一条都应拉得到。
	padSyncPullAll(t, ctx, fac, oaSess.Token, oaBox)
	// 创建人清单里的每一条都应拉得到。
	padSyncPullAll(t, ctx, fac, peSess.Token, peBox)
}

// 云端停用并撤回的平台工艺：厂级工程依赖的仍给示教器，给已收最高修订而不是声明时的旧修订；没人依赖的不给。
func TestPadPinnedPlatformProcess(t *testing.T) {
	// 准备无取消的上下文，后面每次调用都挂在上面。
	ctx := context.Background()
	// 拉起隔离厂库，起不来说明测试库还没就绪。
	h := New(t)
	// 建厂并签发超管激活码，失败则没有厂可测。
	seed, fac, err := h.Provision(ctx, "sa", "超管")
	// 建厂失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建厂的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 开通失败就停，否则后面没有可靠结果。
	if err := seedPass(ctx, fac, "sa", "sa-pass"); err != nil {
		// 把开通的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 登录并取出令牌，失败说明账号没有开通成功。
	sa := mustLogin(t, ctx, fac, "sa", "sa-pass")
	// 整厂操作员，用来在示教器上拉。
	_ = mustCreateRole(t, ctx, fac, sa, "op", "op-pass", factory.RoleOperator)
	// 记下本厂标识，下发的快照要指到这家厂。
	fid := seed.ID

	// 平台工艺 P 第一修订的正文，工程声明依赖时就是这一版。
	pBody := []byte(`{"current":150}`)
	// 组一份可用的平台工艺 P，后面被工程钉住。
	p := factory.ClosureMember{
		ID: id.New(), Kind: factory.KindProcess, Level: factory.AssetLevelPlatform, Name: "平台工艺",
		Status: factory.AssetAvailable, Revision: 1, Content: pBody, Digest: digest.Sum(pBody),
	}
	// 收平台稿失败就停，否则后面没有可靠结果。
	if err := fac.AcceptPlatformDelivery(ctx, sealSnap(factory.KindProcess, p, nil, &fid, nil)); err != nil {
		// 把收平台稿的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 平台工艺 Q 的正文，没有工程钉它。
	qBody := []byte(`{"current":120}`)
	// 组一份可用的平台工艺 Q，用来对照没人钉的情形。
	q := factory.ClosureMember{
		ID: id.New(), Kind: factory.KindProcess, Level: factory.AssetLevelPlatform, Name: "没人钉的平台工艺",
		Status: factory.AssetAvailable, Revision: 1, Content: qBody, Digest: digest.Sum(qBody),
	}
	// 收平台稿失败就停，否则后面没有可靠结果。
	if err := fac.AcceptPlatformDelivery(ctx, sealSnap(factory.KindProcess, q, nil, &fid, nil)); err != nil {
		// 把收平台稿的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}

	// 不指定文件夹，后面新建资产都挂在对应树根。
	direct := factory.WorkContext{}
	// 工程正文引用平台工艺 P，建工程时据此钉依赖。
	body := []byte(`[{"name":"w","processId":"` + p.ID.String() + `"}]`)
	// 超管建一份厂级工程钉住 P，失败说明起草入口坏了。
	proj, err := fac.CreateFactoryProject(ctx, sa, direct, "钉平台工艺的工程", body, nil)
	// 建工程失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建工程的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 依赖应记下 P 的第一修订，没记上则后面断言不成立。
	if len(proj.Deps) != 1 || proj.Deps[0].ID != p.ID || proj.Deps[0].Revision != 1 || !bytes.Equal(proj.Deps[0].Digest, p.Digest) {
		// 依赖没钉上这份平台工艺，用例前提不成立。
		t.Fatalf("deps %+v", proj.Deps)
	}
	// 发布当前修订，失败说明状态不允许发布。
	proj, err = fac.PublishAsset(ctx, sa, proj.ID, proj.Revision)
	// 发布失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把发布的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}

	// 复制 P 准备下发停用修订，正文也换掉。
	pOff := p
	// 停用修订号更高，列表就会按它剔掉 P。
	pOff.Revision = 2
	// 标成停用，厂端列表不再展示。
	pOff.Status = factory.AssetDisabled
	// 换一份正文，免得拉到旧版也能对上摘要。
	pOff.Content = []byte(`{"current":999}`)
	// 摘要跟着新正文重算。
	pOff.Digest = digest.Sum(pOff.Content)
	// 收平台稿失败就停，否则后面没有可靠结果。
	if err := fac.AcceptPlatformDelivery(ctx, sealSnap(factory.KindProcess, pOff, nil, &fid, nil)); err != nil {
		// 把收平台稿的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}
	// 复制 Q 准备下发停用修订。
	qOff := q
	// 停用修订号更高，列表就会按它剔掉 Q。
	qOff.Revision = 2
	// 标成停用，Q 也不再进列表。
	qOff.Status = factory.AssetDisabled
	// 收平台稿失败就停，否则后面没有可靠结果。
	if err := fac.AcceptPlatformDelivery(ctx, sealSnap(factory.KindProcess, qOff, nil, &fid, nil)); err != nil {
		// 把收平台稿的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}

	// op 用平板登录，领人钥和会话。
	sess := padSyncLogin(t, ctx, fac, "op", "op-pass")
	// 只停用未撤回时，清单里的 P 应是已收最高修订。
	ref, ok := padInboxRef(padSyncInbox(t, ctx, fac, sess.Token), p.ID)
	// 清单缺了 P 或退回声明时的旧修订，示教器就会删掉或和别的设备不一致。
	if !ok || ref.Revision != pOff.Revision {
		// 停用后依赖的 P 没按最高修订列出。
		t.Fatalf("disabled pinned ref %+v %v", ref, ok)
	}
	// 撤回下发失败就停，否则后面没有可靠结果。
	if err := fac.RetractPlatformDelivery(ctx, p.ID); err != nil {
		// 把撤回下发的错误打出来并停住，避免继续往下验。
		t.Fatal(err)
	}

	// 撤回后再拉清单，钉住的 P 仍应在。
	box := padSyncInbox(t, ctx, fac, sess.Token)
	// 取出清单里 P 的那一条。
	ref, ok = padInboxRef(box, p.ID)
	// 清单缺了 P 工程在现场就没法焊；退回旧修订则撤回会改变焊接参数。
	if !ok || ref.Revision != pOff.Revision || ref.Level != factory.AssetLevelPlatform {
		// 撤回后依赖的 P 没按最高修订列出。
		t.Fatalf("retracted pinned ref %+v %v", ref, ok)
	}
	// 钉住 P 的工程仍应在清单，没人钉的 Q 不应进来。
	if !padInboxHas(box, proj.ID) || padInboxHas(box, q.ID) {
		// 工程缺了或停用的 Q 漏进来，说明补列范围写偏了。
		t.Fatalf("inbox %+v", box.Closures)
	}

	// 平板拉 P，应拿到最高修订的过站包。
	got, err := fac.PadPullClientClosure(ctx, sess.Token, p.ID)
	// 拉不到、没封信封或种类不对，说明钉住的 P 没放行。
	if err != nil || !contentcrypt.IsEnvelope(got.Wrap) || got.Snapshot.Kind != factory.KindProcess || got.Snapshot.AssetID != p.ID {
		// 断言没通过就停，钉住的平台工艺没按预期下发。
		t.Fatalf("pull pinned %+v %v", got, err)
	}
	// 清单里的整包摘要应和拉到的一致，示教器按它对账。
	if !bytes.Equal(ref.Digest, got.Snapshot.Digest) {
		// 清单和拉包的摘要对不上，示教器会反复重拉。
		t.Fatalf("ref digest %x pull %x", ref.Digest, got.Snapshot.Digest)
	}
	// 用登录人钥打开过站包。
	opened, err := factory.OpenTransit(fac.Store().FactoryID(), sess.Account.ID, sess.UnwrapKey, got)
	// 解不开或成员不止一个，说明封包不对。
	if err != nil || len(opened.Members) != 1 {
		// 断言没通过就停，过站包解不开或形状不对。
		t.Fatalf("open pinned %+v %v", opened, err)
	}
	// 取出唯一的工艺成员。
	m := opened.Members[0]
	// 身份、修订、摘要和正文都应是已收最高修订，不是工程声明时的旧版。
	if m.ID != p.ID || m.Revision != pOff.Revision || !bytes.Equal(m.Digest, pOff.Digest) || !bytes.Equal(m.Content, pOff.Content) {
		// 拿到的不是最高修订，说明退回了声明时的旧版。
		t.Fatalf("pinned member %s rev=%d digest=%x content=%s", m.ID, m.Revision, m.Digest, m.Content)
	}
	// 成员标成停用，示教器工艺列表才不显示它。
	if m.Status != factory.AssetDisabled {
		// 状态没标停用，示教器会把已下架的工艺列出来。
		t.Fatalf("pinned status %s", m.Status)
	}
	// 没人钉的停用平台工艺应按找不到拒绝。
	if _, err := fac.PadPullClientClosure(ctx, sess.Token, q.ID); !errors.Is(err, domain.ErrNotFound) {
		// 拉到了或错因不对，说明停用工艺开了口子。
		t.Fatalf("pull unpinned disabled %v", err)
	}
	// 清单里的每一条都应拉得到，免得同步卡在被拒。
	padSyncPullAll(t, ctx, fac, sess.Token, box)
}

// 取收件箱里这份资产的那一条，没有就报没找到。
func padInboxRef(box factory.ClientInbox, assetID uuid.UUID) (factory.ClosureRef, bool) {
	// 逐条找这份资产，找到即停。
	for _, r := range box.Closures {
		// 身份对上就交回这一条。
		if r.AssetID == assetID {
			return r, true
		}
	}
	return factory.ClosureRef{}, false
}

// 看收件箱里有没有这份资产，没有说明名单漏了。
func padInboxHas(box factory.ClientInbox, id uuid.UUID) bool {
	// 逐条检查这一批结果，任一条偏离即判失败。
	for _, r := range box.Closures {
		// 结果应和这一步的预期一致，偏离说明行为写偏了。
		if r.AssetID == id {
			return true
		}
	}
	return false
}

// 看网页列表里有没有这份资产，用来确认网页口径没变。
func padSyncListHas(rows []factory.AssetView, id uuid.UUID) bool {
	// 逐条找这份资产，找到即停。
	for _, a := range rows {
		// 身份对上就算列出来了。
		if a.ID == id {
			return true
		}
	}
	return false
}

// 按示教器口径裁网页列表：别人的个人级去掉，顺序不变。
func padSyncTrim(rows []factory.AssetView, me uuid.UUID) []factory.AssetView {
	// 备好结果，容量按原列表条数。
	out := make([]factory.AssetView, 0, len(rows))
	// 逐条看归属，别人的个人级跳过。
	for _, a := range rows {
		// 别人的个人级不进示教器清单。
		if a.Level == factory.AssetLevelPersonal && a.CreatorID != me {
			continue
		}
		// 其余条目按原顺序收进来。
		out = append(out, a)
	}
	return out
}

// 审计里有没有这人拉这份被拒的记录，缺了说明没留痕。
func padSyncDenied(rows []audit.Row, actor, assetID uuid.UUID) bool {
	// 逐行找对应的拉包拒绝。
	for _, r := range rows {
		// 动作、结果、对象和操作者都要对上。
		if r.Action == "pad_pull" && r.Result == audit.Deny && r.Target == assetID.String() && r.ActorID != nil && *r.ActorID == actor {
			return true
		}
	}
	return false
}

// 平板登录并核对人钥，失败则后面没有会话可用。
func padSyncLogin(t *testing.T, ctx context.Context, fac *factory.Service, login, pass string) factory.PadSession {
	// 标成辅助函数，失败栈落到调用方。
	t.Helper()
	// 用平板登录厂服，拿会话和人钥。
	sess, err := fac.LoginPad(ctx, login, pass)
	// 登录失败或人钥长度不对就停。
	if err != nil || len(sess.UnwrapKey) != 32 {
		// 平板登录没成，后面无从验证。
		t.Fatalf("pad login %s %+v %v", login, sess, err)
	}
	return sess
}

// 拉示教器清单，失败则后面无从比对。
func padSyncInbox(t *testing.T, ctx context.Context, fac *factory.Service, tok string) factory.ClientInbox {
	// 标成辅助函数，失败栈落到调用方。
	t.Helper()
	// 拉平板收件箱，失败说明会话失效。
	box, err := fac.PadClientInbox(ctx, tok)
	// 拉收件箱失败就停。
	if err != nil {
		// 把拉收件箱的错误打出来并停住。
		t.Fatal(err)
	}
	return box
}

// 清单里的每一条都应拉得到，免得示教器同步停在被拒。
func padSyncPullAll(t *testing.T, ctx context.Context, fac *factory.Service, tok string, box factory.ClientInbox) {
	// 标成辅助函数，失败栈落到调用方。
	t.Helper()
	// 逐条按清单拉包。
	for _, r := range box.Closures {
		// 清单里有的这一条应能拉到。
		got, err := fac.PadPullClientClosure(ctx, tok, r.AssetID)
		// 拉不到或身份不符，说明清单和拉包裁剪不一致。
		if err != nil || got.Snapshot.AssetID != r.AssetID {
			// 清单列了却拉不到，示教器会卡在被拒。
			t.Fatalf("listed but not pullable %s %s %v", r.AssetID, r.Name, err)
		}
	}
}

// 单条正文读不出来仍要列在示教器清单里、不带摘要；漏了它示教器会把本机完好的那份删掉。
func TestPadInboxKeepsUnreadableAsset(t *testing.T) {
	// 准备无取消的上下文，后面每次调用都挂在上面。
	ctx := context.Background()
	// 自己建库并留下库连接，等下要直接弄坏一条正文。
	db, fid := testpg.Fresh(t)
	// 按这家厂装上厂服务。
	fac := factory.NewService(store.Open(db, fid))
	// 夹具不连 WAN，自签租约才能写正文。
	if err := fac.Store().GrantLocalLease(ctx); err != nil {
		// 把错误打出来并停住。
		t.Fatal(err)
	}
	// 写本厂短码才能发号。
	if err := fac.Store().PutFactoryShortCode(ctx, "F01"); err != nil {
		// 把错误打出来并停住。
		t.Fatal(err)
	}
	// 写入首个超管。
	if _, err := fac.AcceptEnrollment(ctx, id.New(), "sa", "超管", personPass("sa")); err != nil {
		// 把错误打出来并停住。
		t.Fatal(err)
	}
	// 超管用默认口令登录拿会话。
	sa := mustLogin(t, ctx, fac, "sa", personPass("sa"))
	// 新建一份厂级工艺，等下把它的正文弄坏。
	bad, err := fac.CreateFactoryProcess(ctx, sa, factory.WorkContext{}, "坏工艺", []byte(`{"current":1}`))
	// 建工艺失败就停。
	if err != nil {
		// 把建工艺的错误打出来并停住。
		t.Fatal(err)
	}
	// 再建一份好的作对照。
	good, err := fac.CreateFactoryProcess(ctx, sa, factory.WorkContext{}, "好工艺", []byte(`{"current":2}`))
	// 建工艺失败就停。
	if err != nil {
		// 把建工艺的错误打出来并停住。
		t.Fatal(err)
	}
	// 直接改库弄坏正文，读它时会解不开。
	if err := db.Exec("UPDATE assets SET content = ? WHERE id = ?", []byte("broken"), bad.ID).Error; err != nil {
		// 改不了库就停。
		t.Fatal(err)
	}
	// 在示教器上登录。
	sess, err := fac.LoginPad(ctx, "sa", personPass("sa"))
	// 登不上就停。
	if err != nil {
		// 把错误打出来并停住。
		t.Fatalf("pad login: %v", err)
	}
	// 拉示教器清单，单条坏不该让整份失败。
	box, err := fac.PadClientInbox(ctx, sess.Token)
	// 清单拉不到就停。
	if err != nil {
		// 把拉清单的错误打出来并停住。
		t.Fatal(err)
	}
	// 按身份找出两条，缺了就是零值。
	refs := map[uuid.UUID]factory.ClosureRef{}
	// 逐条收进表里。
	for _, r := range box.Closures {
		// 按资产身份记下。
		refs[r.AssetID] = r
	}
	// 坏的那条要带着身份、修订、名称、级别和编号，摘要留空。
	if r := refs[bad.ID]; r.Revision != bad.Revision || r.Name != bad.Name || r.Level != bad.Level || r.Code != bad.Code || len(r.Digest) != 0 {
		// 漏了或字段不对就停。
		t.Fatalf("unreadable ref %+v want %+v", r, bad)
	}
	// 好的那条照旧带摘要。
	if r := refs[good.ID]; r.Revision != good.Revision || len(r.Digest) == 0 {
		// 对照那条不对就停。
		t.Fatalf("good ref %+v", r)
	}
}
