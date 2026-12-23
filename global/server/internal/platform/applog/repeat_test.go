package applog

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// 同一失败头两次告警、第三次升错误级、间隔内压下、到点再记并带压下条数；换原因重新数。
func TestRepeatEscalatesAndThrottles(t *testing.T) {
	// 接住输出，逐行核对级别。
	var buf bytes.Buffer
	// 用内存输出建默认日志。
	New(&buf, "test", "test")
	// 用假时钟推进时间。
	clock := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	// 换上假时钟。
	repeats.now = func() time.Time { return clock }
	// 用完换回真时钟。
	t.Cleanup(func() { repeats.now = time.Now })
	// 准备一个固定的失败。
	boom := errors.New("boom")
	// 连着出现六次，每次隔十秒。
	for i := 0; i < 6; i++ {
		// 记一次失败。
		Repeat("k-escalate", "dial failed", boom, "factory", "f1")
		// 时间往前走十秒。
		clock = clock.Add(10 * time.Second)
	}
	// 拆出已写的行。
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	// 六次里只该写三行：两条告警一条错误。
	if len(lines) != 3 {
		// 对不上就报出实际输出。
		t.Fatalf("want 3 lines, got %d: %s", len(lines), buf.String())
	}
	// 头两行是告警级。
	if !strings.Contains(lines[0], `"level":"WARN"`) || !strings.Contains(lines[1], `"level":"WARN"`) {
		// 对不上就报出实际输出。
		t.Fatalf("first two should be WARN: %s", buf.String())
	}
	// 第三行升为错误级并带次数。
	if !strings.Contains(lines[2], `"level":"ERROR"`) || !strings.Contains(lines[2], `"repeats":3`) {
		// 对不上就报出实际输出。
		t.Fatalf("third should be ERROR with repeats: %s", lines[2])
	}
	// 清空输出看到点后的那一条。
	buf.Reset()
	// 过了十分钟间隔。
	clock = clock.Add(10 * time.Minute)
	// 再出现一次。
	Repeat("k-escalate", "dial failed", boom, "factory", "f1")
	// 这条要带上压下的三条。
	if got := buf.String(); !strings.Contains(got, `"suppressed":3`) || !strings.Contains(got, `"repeats":7`) {
		// 对不上就报出实际输出。
		t.Fatalf("want suppressed=3 repeats=7, got %s", got)
	}
	// 清空输出看换原因。
	buf.Reset()
	// 换一个失败原因。
	Repeat("k-escalate", "dial failed", errors.New("other"), "factory", "f1")
	// 新原因从告警级重新数。
	if got := buf.String(); !strings.Contains(got, `"level":"WARN"`) {
		// 对不上就报出实际输出。
		t.Fatalf("new error should restart at WARN, got %s", got)
	}
}
