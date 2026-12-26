// G：登录连续失败到上限就锁。
package service_test

import (
	"context"
	"errors"
	"testing"

	"wmesh/factory/internal/platform/domain"
	factory "wmesh/factory/internal/service"
)

// 同一登录名同一来源连续失败五次就锁；锁住时口令对也拒绝；换来源不受影响；两条登录路共用计数。
func TestLoginFailLimit(t *testing.T) {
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
	// 这台来源的上下文。
	from1 := factory.WithClientIP(ctx, "10.0.0.1")
	// 另一台来源的上下文。
	from2 := factory.WithClientIP(ctx, "10.0.0.2")
	// 先在网页登录错四次，还没到上限。
	for i := 0; i < 4; i++ {
		// 错口令应按口令不对拒绝。
		if _, err := fac.Login(from1, "sa", "wrong"); !errors.Is(err, domain.ErrInvalidCredentials) {
			// 前四次就锁了，阈值不对。
			t.Fatalf("fail %d: %v", i, err)
		}
	}
	// 第五次在示教器登录错，两条路共用计数。
	if _, err := fac.LoginPad(from1, "SA ", "wrong"); !errors.Is(err, domain.ErrInvalidCredentials) {
		// 第五次本身仍按口令不对回。
		t.Fatalf("fail 5: %v", err)
	}
	// 锁住后口令对也要拒绝。
	if _, err := fac.Login(from1, "sa", "sa-pass"); !errors.Is(err, domain.ErrTooManyAttempts) {
		// 锁没生效。
		t.Fatalf("locked web: %v", err)
	}
	// 示教器登录同样被锁。
	if _, err := fac.LoginPad(from1, "sa", "sa-pass"); !errors.Is(err, domain.ErrTooManyAttempts) {
		// 锁没覆盖示教器登录。
		t.Fatalf("locked pad: %v", err)
	}
	// 换一台来源不受影响。
	if _, err := fac.Login(from2, "sa", "sa-pass"); err != nil {
		// 一个来源错多了把别处也锁了。
		t.Fatalf("other source: %v", err)
	}
	// 不存在的登录名错多了也锁，挡住逐个试名字。
	for i := 0; i < 5; i++ {
		// 没有这个人应按凭证不对拒绝。
		if _, err := fac.Login(from2, "ghost", "x"); !errors.Is(err, domain.ErrInvalidCredentials) {
			// 前五次就锁了或回了别的错。
			t.Fatalf("ghost %d: %v", i, err)
		}
	}
	// 第六次应已锁住。
	if _, err := fac.Login(from2, "ghost", "x"); !errors.Is(err, domain.ErrTooManyAttempts) {
		// 试名字没被锁。
		t.Fatalf("ghost locked: %v", err)
	}
}

// 同一来源同时发一大批错口令，锁上之后排队中的也要拒绝，不能按并发数多试。
func TestLoginFailLimitConcurrent(t *testing.T) {
	// 准备无取消的上下文，后面每次调用都挂在上面。
	ctx := factory.WithClientIP(context.Background(), "10.0.0.9")
	// 拉起隔离厂库，起不来说明测试库还没就绪。
	h := New(t)
	// 建厂并写下初始超管，失败则没有厂可测。
	_, fac, err := h.Provision(ctx, "sa", "超管")
	// 建厂失败就停，否则后面没有可靠结果。
	if err != nil {
		// 把建厂的错误打出来并停住。
		t.Fatal(err)
	}
	// 一批六十个，远多于五次上限。
	const burst = 60
	// 收各路结果，留足位置不堵协程。
	errs := make(chan error, burst)
	// 起跑信号，都就位后一起放行。
	start := make(chan struct{})
	// 网页和示教器两条登录路各占一半。
	for i := range burst {
		// 每路一个协程，同时去登。
		go func() {
			// 等起跑信号。
			<-start
			// 单数走示教器登录。
			if i%2 == 1 {
				// 错口令登示教器。
				_, err := fac.LoginPad(ctx, "sa", "wrong")
				// 交回这一路的结果。
				errs <- err
				return
			}
			// 错口令登网页。
			_, err := fac.Login(ctx, "sa", "wrong")
			// 交回这一路的结果。
			errs <- err
		}()
	}
	// 一起放行。
	close(start)
	// 数有几路真的告诉了对错。
	tried := 0
	// 收齐全部结果。
	for range burst {
		// 取一路结果。
		err := <-errs
		// 按结果归类。
		switch {
		// 回口令不对，算真试了一次。
		case errors.Is(err, domain.ErrInvalidCredentials):
			// 记一次。
			tried++
		// 锁住后一律回尝试过多。
		case errors.Is(err, domain.ErrTooManyAttempts):
		// 别的结果都不对。
		default:
			// 出了意料外的错就停。
			t.Fatalf("burst: %v", err)
		}
	}
	// 核口令同时只跑几路，刚好同时核完的可能多出几次，但不能接近并发数。
	if tried < 5 || tried > 20 {
		// 锁没拦住排队的请求。
		t.Fatalf("tried %d of %d", tried, burst)
	}
}
