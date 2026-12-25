package mqttbroker

import (
	"bytes"
	"crypto/tls"
	"errors"
	"net"
	"os"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	"github.com/google/uuid"

	"wmesh/global/internal/platform/testtls"
)

// 起一个只开明文的 Broker，鉴权一律放行，上行送进通道；时限按给定值注入。
func startLimitBroker(t *testing.T, wait time.Duration) (*Broker, chan []byte) {
	// 失败行指到调用用例，不指到夹具。
	t.Helper()
	// 收上行正文，留够位置不堵钩子。
	ups := make(chan []byte, 4)
	// 端口随机占，避免撞端口。
	b, err := ListenWith(Config{Addr: "127.0.0.1:0", ConnectTimeout: wait}, Hooks{
		// 测例不验签名。
		Auth: func(uuid.UUID, int64, []byte) error { return nil },
		// 上行原样送出给断言。
		Up: func(_ uuid.UUID, payload []byte) { ups <- payload },
	})
	// 起不来就停测。
	if err != nil {
		// 停测并带上原因。
		t.Fatalf("listen: %v", err)
	}
	// 测完关掉，端口让出来。
	t.Cleanup(func() { _ = b.Close() })
	return b, ups
}

// 在裸连接上等服务端断开：三秒内读到断开算过，读到超时说明服务端还留着它。
func wantClosed(t *testing.T, conn net.Conn) {
	// 标成辅助，失败行号落到调用它的测试。
	t.Helper()
	// 最多等三秒，远小于默认时限、远大于注入的小时限。
	_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	// 读一个字节就够判断。
	_, err := conn.Read(make([]byte, 1))
	// 读到了数据说明服务端回了别的东西。
	if err == nil {
		// 这里不该有应答。
		t.Fatal("got data, want close")
	}
	// 本端读超时说明服务端没有断开这条连接。
	if errors.Is(err, os.ErrDeadlineExceeded) {
		// 连接还被服务端留着。
		t.Fatal("connection still open after 3s")
	}
}

// 拨一条不做任何握手的裸连接，测完关掉。
func dialRaw(t *testing.T, addr string) net.Conn {
	// 标成辅助，失败行号落到调用它的测试。
	t.Helper()
	// 只建 TCP，不发 MQTT。
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	// 拨不上就停测。
	if err != nil {
		// 停测并带上原因。
		t.Fatalf("dial: %v", err)
	}
	// 测完关掉，避免留着句柄。
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// 手写一个只有包头的 CONNECT，剩余长度按给定值声明。
func connectHead(size int) []byte {
	// 类型是 CONNECT。
	head := []byte{0x10}
	// 剩余长度按 MQTT 变长整数编码，每字节七位。
	for n := size; ; {
		// 取低七位。
		c := byte(n % 128)
		// 剩下的高位留到下一字节。
		n /= 128
		// 后面还有字节就置续位。
		if n > 0 {
			// 续位是最高位。
			c |= 0x80
		}
		// 追加这一字节。
		head = append(head, c)
		// 高位取完就停。
		if n == 0 {
			break
		}
	}
	return head
}

// CONNECT 包头声明的长度超过上限，读包头时就被断开，不等正文；两档长度都试。
func TestOversizeConnectDropped(t *testing.T) {
	// 一档刚过头包上限（远小于通用包长上限），一档过通用包长上限。
	for _, size := range []int{maxConnectSize + 1, maxPacketSize} {
		// 时限用默认的十秒，断开只能是包长造成的。
		b, _ := startLimitBroker(t, 0)
		// 裸连接上手写包头。
		conn := dialRaw(t, b.Addr())
		// 只发包头，不发正文。
		if _, err := conn.Write(connectHead(size)); err != nil {
			// 包头都发不出去。
			t.Fatalf("write %d: %v", size, err)
		}
		// 服务端应立刻断开。
		wantClosed(t, conn)
	}
}

// TLS 口同样在解密后核对头包长度。
func TestOversizeConnectDroppedTLS(t *testing.T) {
	// 现签一套测试证书。
	pki := testtls.New(t)
	// 两个口都开，时限用默认的十秒。
	b, err := ListenWith(Config{Addr: "127.0.0.1:0", TLSAddr: "127.0.0.1:0", TLS: pki.ServerConfig()}, Hooks{})
	// 起不来就停测。
	if err != nil {
		// 停测并带上原因。
		t.Fatalf("listen: %v", err)
	}
	// 测完关掉，端口让出来。
	t.Cleanup(func() { _ = b.Close() })
	// 握手后手写包头。
	conn, err := tls.Dial("tcp", b.TLSAddr(), pki.ClientConfig())
	// 握不上就停测。
	if err != nil {
		// 停测并带上原因。
		t.Fatalf("tls dial: %v", err)
	}
	// 测完关掉，避免留着句柄。
	t.Cleanup(func() { _ = conn.Close() })
	// 只发刚过头包上限的包头。
	if _, err := conn.Write(connectHead(maxConnectSize + 1)); err != nil {
		// 包头都发不出去。
		t.Fatalf("write: %v", err)
	}
	// 服务端应立刻断开。
	wantClosed(t, conn)
}

// 鉴权后的上行超过通用包长上限，连接被断开。
func TestOversizePublishDropped(t *testing.T) {
	// 时限用默认值，断开只能是包长造成的。
	b, _ := startLimitBroker(t, 0)
	// 一家厂。
	fid := uuid.New()
	// 按正常参数连上。
	cli := dialFactory(t, b.Addr(), fid)
	// 往自己的上行发一条正文就已到上限的包，主题合法，断开只能是包长造成的；不等回执。
	cli.Publish(UpTopic(fid), 1, false, bytes.Repeat([]byte("x"), maxPacketSize))
	// 最多等五秒看连接被断开。
	deadline := time.Now().Add(5 * time.Second)
	// 时限内反复看。
	for time.Now().Before(deadline) {
		// 断开了就算过。
		if !cli.IsConnected() {
			return
		}
		// 稍等再看。
		time.Sleep(20 * time.Millisecond)
	}
	// 服务端还留着这条连接。
	t.Fatal("oversize publish kept connection")
}

// 只建连不发数据，过了时限被断开；明文口。
func TestIdleConnectDropped(t *testing.T) {
	// 时限注入成很小的值。
	b, _ := startLimitBroker(t, 200*time.Millisecond)
	// 连上后什么都不发。
	conn := dialRaw(t, b.Addr())
	// 时限一到服务端应断开。
	wantClosed(t, conn)
}

// 只建连不握手也不发数据，过了时限被断开；TLS 口。
func TestIdleConnectDroppedTLS(t *testing.T) {
	// 现签一套测试证书。
	pki := testtls.New(t)
	// 两个口都开，时限注入成很小的值。
	b, err := ListenWith(Config{
		Addr: "127.0.0.1:0", TLSAddr: "127.0.0.1:0", TLS: pki.ServerConfig(), ConnectTimeout: 200 * time.Millisecond,
	}, Hooks{})
	// 起不来就停测。
	if err != nil {
		// 停测并带上原因。
		t.Fatalf("listen: %v", err)
	}
	// 测完关掉，端口让出来。
	t.Cleanup(func() { _ = b.Close() })
	// 连到 TLS 口但不握手。
	conn := dialRaw(t, b.TLSAddr())
	// 时限一到服务端应断开。
	wantClosed(t, conn)
}

// 正常厂连接不受影响：过了接入时限仍在线，上行收得到，超过上行包长上限的下行也发得下去。
func TestLimitsKeepNormalFactory(t *testing.T) {
	// 时限注入成很小的值，连上后故意等过它。
	b, ups := startLimitBroker(t, 200*time.Millisecond)
	// 一家厂。
	fid := uuid.New()
	// 按厂端的参数连上。
	cli := dialFactory(t, b.Addr(), fid)
	// 收下行正文的通道。
	downs := make(chan []byte, 1)
	// 订自己的下行。
	tok := cli.Subscribe(DownTopic(fid), 1, func(_ paho.Client, m paho.Message) { downs <- m.Payload() })
	// 订不上就停测。
	if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		// 停测并带上原因。
		t.Fatalf("subscribe: %v", tok.Error())
	}
	// 等过接入时限：CONNECT 成功后时限应已被保活间隔盖掉。
	time.Sleep(500 * time.Millisecond)
	// 上行一条小指令。
	tok = cli.Publish(UpTopic(fid), 1, false, []byte(`{"typ":"presence"}`))
	// 发不出说明连接被接入时限误断了。
	if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		// 停测并带上原因。
		t.Fatalf("publish up: %v", tok.Error())
	}
	// 业务回调应收到这条上行。
	select {
	// 收到就核对正文。
	case got := <-ups:
		// 正文应原样到达。
		if string(got) != `{"typ":"presence"}` {
			// 上行正文被改了。
			t.Fatalf("up payload: %s", got)
		}
	// 五秒没到算失败。
	case <-time.After(5 * time.Second):
		// 上行没到业务。
		t.Fatal("up not delivered")
	}
	// 内嵌下发一条超过上行包长上限的正文，核对下行不受该上限约束。
	big := bytes.Repeat([]byte("x"), maxPacketSize+1024)
	// 走本进程下发。
	if err := b.Publish(fid, big); err != nil {
		// 下发被拒。
		t.Fatalf("publish down: %v", err)
	}
	// 厂端应完整收到。
	select {
	// 收到就核对长度。
	case got := <-downs:
		// 长度应一致。
		if len(got) != len(big) {
			// 下行被截断。
			t.Fatalf("down len %d, want %d", len(got), len(big))
		}
	// 十秒没到算失败。
	case <-time.After(10 * time.Second):
		// 大下行没到厂端。
		t.Fatal("big down not delivered")
	}
}
