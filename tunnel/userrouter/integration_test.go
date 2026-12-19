package userrouter_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/p4gefau1t/trojan-go/common"
	"github.com/p4gefau1t/trojan-go/config"
	"github.com/p4gefau1t/trojan-go/proxy"
	_ "github.com/p4gefau1t/trojan-go/proxy/client"
	_ "github.com/p4gefau1t/trojan-go/proxy/server"
	"github.com/p4gefau1t/trojan-go/tunnel"
)

// businessPayload 是目标实际应收到的全部 HTTP 业务数据。
const businessPayload = "GET / HTTP/1.1\r\nHost: target.example\r\n\r\n"

// testListener 创建只用于本机测试的 TCP 监听并登记连接清理。
func testListener(t *testing.T, handle func(net.Conn)) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	closed := false
	t.Cleanup(func() {
		listener.Close()
		mu.Lock()
		defer mu.Unlock()
		closed = true
		for _, conn := range conns {
			conn.Close()
		}
	})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			if closed {
				mu.Unlock()
				conn.Close()
				return
			}
			conns = append(conns, conn)
			mu.Unlock()
			go func() {
				defer conn.Close()
				conn.SetDeadline(time.Now().Add(5 * time.Second))
				handle(conn)
			}()
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

// testUDP 创建本地数据报回显服务，可保留 SOCKS5 包头以模拟中继。
func testUDP(t *testing.T, marker string, socks bool) *net.UDPConn {
	t.Helper()
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { socket.Close() })
	go func() {
		buf := make([]byte, 16384)
		for {
			n, from, err := socket.ReadFromUDP(buf)
			if err != nil {
				return
			}
			data := append([]byte(nil), buf[:n]...)
			if socks {
				if n < 4 {
					continue
				}
				r := bytes.NewReader(data[3:])
				address := new(tunnel.Address)
				if err := address.ReadFrom(r); err != nil {
					continue
				}
				headerLen := len(data) - r.Len()
				data = append(append(data[:headerLen:headerLen], []byte(marker)...), data[headerLen:]...)
			} else {
				data = append([]byte(marker), data...)
			}
			socket.WriteToUDP(data, from)
		}
	}()
	return socket
}

// testSocksProxy 模拟要求独立上游凭据的 SOCKS5 落地，支持 TCP 和 UDP。
func testSocksProxy(t *testing.T, marker string) int {
	t.Helper()
	udp := testUDP(t, marker, true)
	return testListener(t, func(conn net.Conn) {
		greeting := [2]byte{}
		if _, err := io.ReadFull(conn, greeting[:]); err != nil || greeting[0] != 5 {
			return
		}
		methods := make([]byte, greeting[1])
		if _, err := io.ReadFull(conn, methods); err != nil || !bytes.Contains(methods, []byte{2}) {
			return
		}
		conn.Write([]byte{5, 2})
		header := [2]byte{}
		if _, err := io.ReadFull(conn, header[:]); err != nil || header[0] != 1 {
			return
		}
		username := make([]byte, header[1])
		if _, err := io.ReadFull(conn, username); err != nil {
			return
		}
		length := [1]byte{}
		if _, err := io.ReadFull(conn, length[:]); err != nil {
			return
		}
		password := make([]byte, length[0])
		if _, err := io.ReadFull(conn, password); err != nil || string(username) != "exit-user" || string(password) != "exit-pass" {
			return
		}
		conn.Write([]byte{1, 0})
		command := [3]byte{}
		if _, err := io.ReadFull(conn, command[:]); err != nil {
			return
		}
		target := new(tunnel.Address)
		if err := target.ReadFrom(conn); err != nil {
			return
		}
		reply := bytes.NewBuffer([]byte{5, 0, 0})
		if command[1] == 3 {
			// 返回通配中继 IP，验证客户端能替换成控制连接的远程 IP。
			address := tunnel.NewAddressFromHostPort("udp", "0.0.0.0", udp.LocalAddr().(*net.UDPAddr).Port)
			address.WriteTo(reply)
			conn.Write(reply.Bytes())
			conn.SetDeadline(time.Time{})
			io.Copy(io.Discard, conn)
			return
		}
		if command[1] != 1 {
			return
		}
		tunnel.NewAddressFromHostPort("tcp", "0.0.0.0", 0).WriteTo(reply)
		conn.Write(reply.Bytes())
		payload := make([]byte, len(businessPayload))
		if _, err := io.ReadFull(conn, payload); err == nil {
			conn.Write(append([]byte(marker), payload...))
		}
	})
}

// testClient 创建真实 Trojan 客户端协议栈，按需开启 Mux。
func testClient(t *testing.T, serverPort int, password string, mux bool) tunnel.Client {
	t.Helper()
	data := fmt.Sprintf(`{"remote_addr":"127.0.0.1","remote_port":%d,"password":[%q]}`, serverPort, password)
	ctx, err := config.WithJSONConfig(context.Background(), []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	stack := []string{"TRANSPORT", "TROJAN"}
	if mux {
		stack = append(stack, "MUX", "SIMPLESOCKS")
	}
	client, err := proxy.CreateClientStack(ctx, stack)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); cancel() })
	return client
}

// TestServerRoutingEndToEnd 覆盖真实认证、用户隔离、Mux 和多目标 UDP 路由。
func TestServerRoutingEndToEnd(t *testing.T) {
	jpPort, usPort := testSocksProxy(t, "JP:"), testSocksProxy(t, "US:")
	directPort := testListener(t, func(conn net.Conn) {
		payload := make([]byte, len(businessPayload))
		if _, err := io.ReadFull(conn, payload); err == nil {
			conn.Write(append([]byte("DIRECT:"), payload...))
		}
	})
	directUDP := testUDP(t, "DIRECT:", false)
	data := fmt.Sprintf(`
run-type: server
local-addr: 127.0.0.1
local-port: 0
remote-addr: 127.0.0.1
remote-port: %d
disable-http-check: true
password: [alice-secret, bob-secret, carol-secret, legacy-secret]
transport-plugin:
  enabled: true
  type: plaintext
user-routing:
  alice:
    password: alice-secret
    proxies:
      - {name: jp, type: socks5, server: 127.0.0.1, port: %d, username: exit-user, password: exit-pass, udp: true}
      - {name: us, type: socks5, server: 127.0.0.1, port: %d, username: exit-user, password: exit-pass, udp: true}
    rules:
      - DOMAIN,blocked.example,REJECT
      - DOMAIN-SUFFIX,jp.example,jp
      - DOMAIN-SUFFIX,us.example,us
      - MATCH,DIRECT
  bob:
    password: bob-secret
    proxies:
      - {name: jp, type: socks5, server: 127.0.0.1, port: %d, username: exit-user, password: exit-pass, udp: true}
    rules:
      - DOMAIN-SUFFIX,jp.example,jp
      - MATCH,DIRECT
  carol:
    password: carol-secret
`, directPort, jpPort, usPort, usPort)
	// 先获取可用端口，再交由标准服务端创建完整入站树。
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serverPort := probe.Addr().(*net.TCPAddr).Port
	probe.Close()
	data = stringsReplacePort(data, serverPort)
	server, err := proxy.NewProxyFromConfigData([]byte(data), false)
	if err != nil {
		t.Fatal(err)
	}
	stopped := make(chan struct{})
	go func() { server.Run(); close(stopped) }()
	t.Cleanup(func() {
		server.Close()
		select {
		case <-stopped:
		case <-time.After(5 * time.Second):
			t.Error("server did not stop")
		}
	})

	for _, mux := range []bool{false, true} {
		t.Run(fmt.Sprintf("mux=%v", mux), func(t *testing.T) {
			alice := testClient(t, serverPort, "alice-secret", mux)
			checkTCP(t, alice, "one.jp.example", 443, "JP:")
			checkTCP(t, alice, "one.us.example", 443, "US:")
			checkTCP(t, alice, "127.0.0.1", directPort, "DIRECT:")
			bob := testClient(t, serverPort, "bob-secret", mux)
			checkTCP(t, bob, "one.jp.example", 443, "US:")
			carol := testClient(t, serverPort, "carol-secret", mux)
			checkTCP(t, carol, "127.0.0.1", directPort, "DIRECT:")
			legacy := testClient(t, serverPort, "legacy-secret", mux)
			checkTCP(t, legacy, "127.0.0.1", directPort, "DIRECT:")

			packet, err := alice.DialPacket(nil)
			if err != nil {
				t.Fatal(err)
			}
			defer packet.Close()
			// 同一个 UDP 关联先丢弃被拒绝的数据报，再访问多个落地和直连目标。
			if _, err := packet.WriteWithMetadata([]byte("drop"), &tunnel.Metadata{Address: tunnel.NewAddressFromHostPort("udp", "blocked.example", 53)}); err != nil {
				t.Fatal(err)
			}
			for _, target := range []struct {
				// host 是数据报目标。
				host string
				// port 是目标端口。
				port int
				// marker 是应选出口的标记。
				marker string
			}{{"one.jp.example", 53, "JP:"}, {"one.us.example", 53, "US:"}, {"127.0.0.1", directUDP.LocalAddr().(*net.UDPAddr).Port, "DIRECT:"}} {
				packet.SetDeadline(time.Now().Add(5 * time.Second))
				if _, err := packet.WriteWithMetadata([]byte(businessPayload), &tunnel.Metadata{Address: tunnel.NewAddressFromHostPort("udp", target.host, target.port)}); err != nil {
					t.Fatal(err)
				}
				buf := make([]byte, 4096)
				n, _, err := packet.ReadWithMetadata(buf)
				if err != nil || string(buf[:n]) != target.marker+businessPayload {
					t.Fatalf("UDP target %s: got %q, err %v", target.host, buf[:n], err)
				}
			}
		})
	}
}

// stringsReplacePort 替换测试配置中唯一的临时入站端口。
func stringsReplacePort(data string, port int) string {
	return string(bytes.Replace([]byte(data), []byte("local-port: 0"), []byte("local-port: "+strconv.Itoa(port)), 1))
}

// checkTCP 验证目标收到原始业务数据，且没有路由用户标识或额外代理头。
func checkTCP(t *testing.T, client tunnel.Client, host string, port int, marker string) {
	t.Helper()
	conn, err := client.DialConn(tunnel.NewAddressFromHostPort("tcp", host, port), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(conn, businessPayload); err != nil {
		t.Fatal(err)
	}
	want := marker + businessPayload
	buf := make([]byte, len(want))
	if _, err := io.ReadFull(conn, buf); err != nil || string(buf) != want {
		t.Fatalf("TCP %s:%d: got %q, err %v", host, port, buf, err)
	}
}

// TestIdentityNeverSerialized 确认内部路由用户字段不会出现在 Trojan 或 SimpleSocks 地址报文中。
func TestIdentityNeverSerialized(t *testing.T) {
	metadata := &tunnel.Metadata{Command: 1, Address: tunnel.NewAddressFromHostPort("tcp", "example.com", 443)}
	var plain, identified bytes.Buffer
	if err := metadata.WriteTo(&plain); err != nil {
		t.Fatal(err)
	}
	metadata.UserHash = "private-user-identity"
	if err := metadata.WriteTo(&identified); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(plain.Bytes(), identified.Bytes()) {
		t.Fatal("user identity changed wire payload")
	}
	jsonData, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	yamlData, err := yaml.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(jsonData, []byte(metadata.UserHash)) || bytes.Contains(yamlData, []byte(metadata.UserHash)) {
		t.Fatal("user identity leaked through generic serialization")
	}
	decoded := new(tunnel.Metadata)
	if err := decoded.ReadFrom(&identified); err != nil || decoded.UserHash != "" {
		t.Fatalf("wire data contained an authenticated identity: %v", err)
	}
}

// TestServerHotReloadEndToEnd 验证普通及 Mux 真实连接：仅当前用户旧连接断开，新规则立即生效，其他用户旧连接正常。
func TestServerHotReloadEndToEnd(t *testing.T) {
	for _, mux := range []bool{false, true} {
		t.Run(fmt.Sprintf("mux=%v", mux), func(t *testing.T) {
			echoPort := testListener(t, func(connection net.Conn) { io.Copy(connection, connection) })
			probe, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			port := probe.Addr().(*net.TCPAddr).Port
			probe.Close()
			data := fmt.Sprintf(`{"run_type":"server","local_addr":"127.0.0.1","local_port":%d,"remote_addr":"127.0.0.1","remote_port":%d,"disable_http_check":true,"password":["alice-secret","bob-secret"],"transport_plugin":{"enabled":true,"type":"plaintext"},"user_routing":{"alice":{"password":"alice-secret","rules":["MATCH,DIRECT"]},"bob":{"password":"bob-secret","rules":["MATCH,DIRECT"]}}}`, port, echoPort)
			directory, err := os.MkdirTemp("/tmp", "routing-e2e-")
			if err != nil {
				t.Fatal(err)
			}
			defer os.RemoveAll(directory)
			path := filepath.Join(directory, "config.json")
			if err = os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			server, err := proxy.NewProxyFromConfigData([]byte(data), true)
			if err != nil {
				t.Fatal(err)
			}
			control, err := server.StartRoutingControl(path, true)
			if err != nil {
				server.Close()
				t.Fatal(err)
			}
			defer control.Close()
			done := make(chan struct{})
			go func() { server.Run(); close(done) }()
			defer func() {
				server.Close()
				select {
				case <-done:
				case <-time.After(3 * time.Second):
					t.Error("server failed to stop")
				}
			}()
			alice, bob := testClient(t, port, "alice-secret", mux), testClient(t, port, "bob-secret", mux)
			address := tunnel.NewAddressFromHostPort("tcp", "127.0.0.1", echoPort)
			a, err := alice.DialConn(address, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close()
			b, err := bob.DialConn(address, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer b.Close()
			exchange := func(connection net.Conn) {
				t.Helper()
				connection.SetDeadline(time.Now().Add(3 * time.Second))
				if _, err := connection.Write([]byte("hello")); err != nil {
					t.Fatal(err)
				}
				buffer := make([]byte, 5)
				if _, err := io.ReadFull(connection, buffer); err != nil || string(buffer) != "hello" {
					t.Fatal("connection failed", err)
				}
			}
			exchange(a)
			exchange(b)
			updated := bytes.Replace([]byte(data), []byte(`"alice":{"password":"alice-secret","rules":["MATCH,DIRECT"]}`), []byte(`"alice":{"password":"alice-secret","rules":["MATCH,REJECT"]}`), 1)
			if err = os.WriteFile(path, updated, 0600); err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(updated)
			payload, _ := json.Marshal(map[string]string{"config_sha256": hex.EncodeToString(digest[:]), "user_hash": common.SHA224String("alice-secret")})
			transport := &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", path+".routing.sock")
			}}
			defer transport.CloseIdleConnections()
			response, err := (&http.Client{Transport: transport}).Post("http://routing/reload", "application/json", bytes.NewReader(payload))
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			if response.StatusCode != 200 {
				t.Fatalf("reload HTTP %d", response.StatusCode)
			}
			a.SetReadDeadline(time.Now().Add(2 * time.Second))
			buffer := make([]byte, 1)
			if _, err = a.Read(buffer); err == nil {
				t.Fatal("当前用户旧连接未立即断开")
			} else if timeout, ok := err.(net.Error); ok && timeout.Timeout() {
				t.Fatal("当前用户旧连接仍未关闭")
			}
			exchange(b)
			next, err := alice.DialConn(address, nil)
			if err == nil {
				defer next.Close()
				next.SetDeadline(time.Now().Add(2 * time.Second))
				next.Write([]byte("reject"))
				if _, err = next.Read(buffer); err == nil {
					t.Fatal("当前用户新连接未使用拒绝规则")
				}
			}
			newest, err := bob.DialConn(address, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer newest.Close()
			exchange(newest)
		})
	}
}
