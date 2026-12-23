package applog

import (
	"log/slog"
	"sync"
	"time"
)

const (
	repeatEscalate = 3                // 同一失败连续第几次起升为错误级
	repeatEvery    = 10 * time.Minute // 升级之后同一失败最多隔多久再记一条
	repeatForget   = 30 * time.Minute // 这么久没再出现就当新的一轮，从告警级重新数
)

// repeatState 是一处重试点上同一个失败的出现情况。
type repeatState struct {
	sig     string    // 失败原文，换了原因就重新数
	n       int       // 这一轮连续出现了几次
	seen    time.Time // 最近一次出现的时间
	logged  time.Time // 最近一次真正写进日志的时间
	skipped int       // 上次写日志之后压下没记的条数
}

// repeats 按重试点记着各自的失败，进程内共用一份。
var repeats = struct {
	sync.Mutex                         // 护住下面这张表
	m          map[string]*repeatState // 重试点到出现情况
	now        func() time.Time        // 取当前时间，测试里换成假时钟
}{m: map[string]*repeatState{}, now: time.Now}

// Repeat 记一条会被重试反复打出的失败：头两次照常告警，第三次起升为错误级，之后同一失败每十分钟只记一条并带上压下的条数。
// key 要能分开不同重试点和不同厂；err 的原文变了就当新失败重新数。
func Repeat(key, msg string, err error, args ...any) {
	// 失败原文用来认是不是同一个失败，没有原文就按空串认。
	sig := ""
	// 有失败才取原文。
	if err != nil {
		// 取出失败原文。
		sig = err.Error()
	}
	// 记数要改共用的表，先占住。
	repeats.Lock()
	// 取当前时间，过期和间隔都从这里算。
	now := repeats.now()
	// 取出这处重试点上次的情况。
	st, ok := repeats.m[key]
	// 没记过、换了原因或隔了很久，都当新的一轮。
	if !ok || st.sig != sig || now.Sub(st.seen) > repeatForget {
		// 从头数这一轮。
		st = &repeatState{sig: sig}
		// 登记回表里。
		repeats.m[key] = st
	}
	// 这一轮又出现一次。
	st.n++
	// 记下最近出现的时间。
	st.seen = now
	// 取出这次要带的次数。
	n := st.n
	// 升级之后还在间隔内就压下不记。
	if n > repeatEscalate && now.Sub(st.logged) < repeatEvery {
		// 记一笔被压下的条数。
		st.skipped++
		// 放开表，这次不写日志。
		repeats.Unlock()
		return
	}
	// 取出压下的条数，随这条一起报。
	skipped := st.skipped
	// 报过就清零。
	st.skipped = 0
	// 记下这次写日志的时间。
	st.logged = now
	// 表用完就放开，写日志不占锁。
	repeats.Unlock()
	// 带上失败原文，和原来的日志字段一致。
	args = append(args, "err", err)
	// 还没到升级次数就照常告警。
	if n < repeatEscalate {
		// 头两次按告警级记。
		slog.Warn(msg, args...)
		return
	}
	// 持续失败按错误级记，带上已连续几次和压下几条。
	slog.Error(msg, append(args, "repeats", n, "suppressed", skipped)...)
}
