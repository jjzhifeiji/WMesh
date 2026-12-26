package service

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"wmesh/global/internal/platform/audit"
	"wmesh/global/internal/platform/domain"
	"wmesh/global/internal/platform/secret"
)

const sessionTTL = 12 * time.Hour // 在线会话有效期；过期后必须重新登录

const minPasswordLen = 8 // 新密码至少几个字，和前端改密表单同一口径

// checkNewPassword 新密码按字数至少 8 个，绕过前端直调接口也设不进弱口令。
func checkNewPassword(password string) error {
	// 按字数而不是字节数，和前端表单口径一致。
	if utf8.RuneCountInString(password) < minPasswordLen {
		return domain.ErrPasswordTooShort
	}
	return nil
}

// BootstrapAdmin 写入唯一 WAN 管理员；已有管理员则拒绝并留审计。
func (s *Auth) BootstrapAdmin(ctx context.Context, loginName, password string) error {
	// 引导口令同样要够长，弱口令不进库。
	if err := checkNewPassword(password); err != nil {
		// 引导被拒就留审计，不写口令。
		_ = s.audit(ctx, nil, &loginName, nil, "bootstrap_wan_admin", loginName, audit.Deny)
		return err
	}
	// 只存哈希，不落密码原文。
	hash, err := secret.HashPassword(password)
	// 原文不进库，也不进审计。
	if err != nil {
		return err
	}
	// 写入唯一 WAN 管理员；已有则拒绝。
	if _, err := s.store.CreateAdmin(ctx, loginName, hash); err != nil {
		// 引导被拒就留审计，不写口令。
		_ = s.audit(ctx, nil, &loginName, nil, "bootstrap_wan_admin", loginName, audit.Deny)
		return err
	}
	// 引导成功才记允许。
	return s.audit(ctx, nil, &loginName, nil, "bootstrap_wan_admin", loginName, audit.Allow)
}

// Login 校验 WAN 密码并开会话；失败只记被声明登录名，不记密码。
// 失败总闸关着时不查账号、不比口令，存在与否回的都一样。
func (s *Auth) Login(ctx context.Context, loginName, password string) (string, error) {
	// 总闸没余量就先拒，挡住多来源慢慢爆破。
	if s.loginFails.Tokens() < 1 {
		// 被总闸挡下也记拒绝，留下被声明登录名。
		_ = s.audit(ctx, nil, &loginName, nil, "login", "wan throttled", audit.Deny)
		return "", domain.ErrTooManyAttempts
	}
	// 失败一律记拒绝；不存在也当口令错，不记密码。
	admin, err := s.store.AdminByLogin(ctx, loginName)
	// 库连不上等内部故障照实交回，不当密码错，也不扣总闸名额。
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return "", err
	}
	// 没有这个登录名就拒绝。
	if err != nil {
		// 登录失败扣总闸一个名额，成功不扣。
		s.loginFails.Allow()
		// 登录失败记拒绝，不把口令写入审计。
		_ = s.audit(ctx, nil, &loginName, nil, "login", "wan", audit.Deny)
		return "", domain.ErrInvalidCredentials
	}
	// 口令不对则拒绝，并记登录失败。
	if !secret.VerifyPassword(admin.PasswordHash, password) {
		// 登录失败扣总闸一个名额，成功不扣。
		s.loginFails.Allow()
		// 登录失败记拒绝，不把口令写入审计。
		_ = s.audit(ctx, &admin.ID, &loginName, nil, "login", "wan", audit.Deny)
		return "", domain.ErrInvalidCredentials
	}
	// 发一次性会话令牌，只存哈希。
	token, err := secret.RandomToken()
	// 只把哈希留下，原文交还持有者。
	if err != nil {
		return "", err
	}
	// 新建失败就停，避免留下半截记录。
	if _, err := s.store.CreateSession(ctx, admin.ID, secret.TokenHash(token), time.Now().UTC().Add(sessionTTL)); err != nil {
		return "", err
	}
	// 登录成功才记允许。
	if err := s.audit(ctx, &admin.ID, &loginName, nil, "login", "wan", audit.Allow); err != nil {
		// 审计没记下则作废刚开的会话。
		_ = s.store.DeleteSessionByTokenHash(ctx, secret.TokenHash(token))
		return "", err
	}
	return token, nil
}

// ChangePassword 核对当前密码后改密并作废其它会话；核错与登录共用失败总闸，审计不写原文。
func (s *Auth) ChangePassword(ctx context.Context, token, currentPassword, newPassword string) error {
	// 只能改自己的日常密码。
	admin, err := s.RequireAdmin(ctx, token)
	// 无效就不能继续，不当已经登录。
	if err != nil {
		return err
	}
	// 新密码太短先拒，不碰总闸，也不核当前密码。
	if err := checkNewPassword(newPassword); err != nil {
		// 改密被拒也留审计，不写口令。
		_ = s.audit(ctx, &admin.ID, &admin.LoginName, nil, "change_password", admin.ID.String(), audit.Deny)
		return err
	}
	// 和登录共用失败总闸，没余量就先拒，捡到会话也不能借改密爆破。
	if s.loginFails.Tokens() < 1 {
		// 被总闸挡下也记拒绝，不写口令。
		_ = s.audit(ctx, &admin.ID, &admin.LoginName, nil, "change_password", admin.ID.String(), audit.Deny)
		return domain.ErrTooManyAttempts
	}
	// 当前密码不对就拒绝，捡到的会话不能改密接管。
	if !secret.VerifyPassword(admin.PasswordHash, currentPassword) {
		// 核对失败和登录失败一样扣总闸一个名额。
		s.loginFails.Allow()
		// 改密被拒也留审计，不写口令。
		_ = s.audit(ctx, &admin.ID, &admin.LoginName, nil, "change_password", admin.ID.String(), audit.Deny)
		return domain.ErrWrongCurrentPassword
	}
	// 只存新哈希，不落原文。
	hash, err := secret.HashPassword(newPassword)
	// 原文不进库，也不进审计。
	if err != nil {
		return err
	}
	// 换口令并作废其它会话同一事务，泄露的旧令牌随之失效。
	if err := s.store.ReplaceAdminPasswordKeepSession(ctx, admin.ID, hash, secret.TokenHash(token)); err != nil {
		return err
	}
	// 改密成功才记允许。
	return s.audit(ctx, &admin.ID, &admin.LoginName, nil, "change_password", admin.ID.String(), audit.Allow)
}

// ResetAdminPassword 按登录名覆盖唯一管理员密码哈希，作废其全部会话，并记下这次重置的口令。
func (s *Auth) ResetAdminPassword(ctx context.Context, loginName, password string) error {
	// 重置口令同样要够长，弱口令不进库。
	if err := checkNewPassword(password); err != nil {
		// 重置被拒就留审计，不写新口令。
		_ = s.audit(ctx, nil, &loginName, nil, "reset_wan_admin", loginName, audit.Deny)
		return err
	}
	// 按登录名找唯一管理员。
	admin, err := s.store.AdminByLogin(ctx, loginName)
	// 会话或账号无效就拒绝。
	if err != nil {
		// 重置被拒就留审计，不写新口令。
		_ = s.audit(ctx, nil, &loginName, nil, "reset_wan_admin", loginName, audit.Deny)
		return err
	}
	// 只存新哈希。
	hash, err := secret.HashPassword(password)
	// 原文不进库，也不进审计。
	if err != nil {
		return err
	}
	// 覆盖哈希、作废全部会话、记重置标记同一事务，不留半截。
	if err := s.store.ResetAdminPasswordMarked(ctx, admin.ID, loginName, hash); err != nil {
		return err
	}
	// 重置成功才记允许。
	return s.audit(ctx, &admin.ID, &loginName, nil, "reset_wan_admin", admin.ID.String(), audit.Allow)
}

// ResetAdminPasswordOnce 按配置重置只生效一次：同一口令已重置过就跳过，交回这次是否真的重置了。
// 管理员之后自己改了密码，变量没删、口令没换也不会再被盖回；换一个新口令才再生效。
func (s *Auth) ResetAdminPasswordOnce(ctx context.Context, loginName, password string) (bool, error) {
	// 先看这个登录名上次按配置重置用的是哪个口令。
	prev, err := s.store.AdminResetHash(ctx, loginName)
	// 读库出错就停，不能当没重置过再盖一次。
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return false, err
	}
	// 同一口令已经重置过，这次跳过。
	if err == nil && secret.VerifyPassword(prev, password) {
		return false, nil
	}
	// 没重置过或换了新口令才真的重置。
	if err := s.ResetAdminPassword(ctx, loginName, password); err != nil {
		return false, err
	}
	return true, nil
}

// MarkAdminReset 引导时已按配置口令建号，就当这一口令已重置过，之后重启不再盖回。
func (s *Auth) MarkAdminReset(ctx context.Context, loginName, password string) error {
	// 标记只存慢哈希，不落原文。
	hash, err := secret.HashPassword(password)
	// 原文不进库，也不进审计。
	if err != nil {
		return err
	}
	// 记下标记，失败交回调用方。
	return s.store.MarkAdminReset(ctx, loginName, hash)
}

// Logout 结束当前 WAN 会话，不等于停用管理员。
func (s *Auth) Logout(ctx context.Context, token string) error {
	// 按令牌哈希取当前会话，原文不入库。
	sess, err := s.store.SessionByTokenHash(ctx, secret.TokenHash(token))
	// 这一步失败就停，避免留下半截。
	if err != nil {
		// 没有这条会话或已过期才算未登录；库故障照实交回。
		if !errors.Is(err, domain.ErrSessionExpired) && !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		// 没找到会话也记拒绝。
		s.auditAnon(ctx, nil, "logout", "wan")
		return domain.ErrUnauthorized
	}
	// 删掉这条会话。
	if err := s.store.DeleteSessionByTokenHash(ctx, secret.TokenHash(token)); err != nil {
		return err
	}
	// 登出成功才记允许。
	return s.audit(ctx, &sess.AdminID, nil, nil, "logout", "wan", audit.Allow)
}

// RequireAdmin 用会话取出当前 WAN 管理员；会话无效则拒绝。
// 只有令牌对不上或已过期才回未登录，库读失败照实交回，免得把在线的管理员踢回登录页。
func (s *kernel) RequireAdmin(ctx context.Context, token string) (Admin, error) {
	// 按令牌哈希取会话；无效则拒绝。
	sess, err := s.store.SessionByTokenHash(ctx, secret.TokenHash(token))
	// 这一步失败就停，避免留下半截。
	if err != nil {
		// 库连不上等内部故障照实交回，回 5xx 而不是 401。
		if !errors.Is(err, domain.ErrSessionExpired) && !errors.Is(err, domain.ErrNotFound) {
			return Admin{}, err
		}
		return Admin{}, domain.ErrUnauthorized
	}
	// 按管理员处理，失败就不能继续。
	return s.store.AdminByID(ctx, sess.AdminID)
}
