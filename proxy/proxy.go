package proxy

import (
	"context"
	"github.com/p4gefau1t/trojan-go/statistic"
	"io"
	"math/rand"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/p4gefau1t/trojan-go/common"
	"github.com/p4gefau1t/trojan-go/config"
	"github.com/p4gefau1t/trojan-go/log"
	"github.com/p4gefau1t/trojan-go/tunnel"
)

const Name = "PROXY"

const (
	MaxPacketSize = 1024 * 8
)

// Proxy relay connections and packets
type Proxy struct {
	// lifecycle 保护启动与关闭之间的等待计数登记。
	lifecycle sync.Mutex
	// closed 阻止关闭后再次启动。
	closed bool
	// closeOnce 确保底层资源只关闭一次。
	closeOnce sync.Once
	// relays 等待收发与计数回调完成。
	relays  sync.WaitGroup
	sources []tunnel.Server
	sink    tunnel.Client
	ctx     context.Context
	cancel  context.CancelFunc
}

// Run 登记接收循环之后才允许关闭方等待。
func (p *Proxy) Run() error {
	p.lifecycle.Lock()
	if p.closed {
		p.lifecycle.Unlock()
		return nil
	}
	p.relayConnLoop()
	p.relayPacketLoop()
	p.lifecycle.Unlock()
	<-p.ctx.Done()
	return nil
}

// Close 先停止连接收发，再提交认证器中尚未落库的流量。
func (p *Proxy) Close() error {
	p.closeOnce.Do(func() {
		p.lifecycle.Lock()
		p.closed = true
		p.cancel()
		p.lifecycle.Unlock()
		p.sink.Close()
		for _, source := range p.sources {
			source.Close()
		}
		done := make(chan struct{})
		go func() { p.relays.Wait(); close(done) }()
		select {
		case <-done:
			p.closeAuthenticators()
		case <-time.After(5 * time.Second):
			// 异常底层连接未及时退出时，等其停止后再关闭数据库，保留尾部计数。
			go func() { <-done; p.closeAuthenticators() }()
		}
	})
	return nil
}

// relayConnLoop 将入站连接转发到出站，并在需要时传递内部认证身份。
func (p *Proxy) relayConnLoop() {
	for _, source := range p.sources {
		p.relays.Add(1)
		go func(source tunnel.Server) {
			defer p.relays.Done()
			for {
				inbound, err := source.AcceptConn(nil)
				if err != nil {
					select {
					case <-p.ctx.Done():
						log.Debug("exiting")
						return
					default:
					}
					log.Error(common.NewError("failed to accept connection").Base(err))
					continue
				}
				p.relays.Add(1)
				go func(inbound tunnel.Conn) {
					defer p.relays.Done()
					defer inbound.Close()
					// 支持用户路由的出站接收完整元信息，其余出站保持原有调用方式。
					var outbound tunnel.Conn
					var err error
					if dialer, ok := p.sink.(tunnel.MetadataDialer); ok {
						outbound, err = dialer.DialConnWithMetadata(inbound.Metadata())
					} else {
						outbound, err = p.sink.DialConn(inbound.Metadata().Address, nil)
					}
					if err != nil {
						log.Error(common.NewError("proxy failed to dial connection").Base(err))
						return
					}
					defer outbound.Close()
					errChan := make(chan error, 2)
					p.relays.Add(2)
					copyConn := func(a, b net.Conn) {
						defer p.relays.Done()
						_, err := io.Copy(a, b)
						errChan <- err
					}
					go copyConn(inbound, outbound)
					go copyConn(outbound, inbound)
					select {
					case err = <-errChan:
						if err != nil {
							log.Error(err)
						}
					case <-p.ctx.Done():
						log.Debug("shutting down conn relay")
						return
					}
					log.Debug("conn relay ends")
				}(inbound)
			}
		}(source)
	}
}

func (p *Proxy) relayPacketLoop() {
	for _, source := range p.sources {
		p.relays.Add(1)
		go func(source tunnel.Server) {
			defer p.relays.Done()
			for {
				inbound, err := source.AcceptPacket(nil)
				if err != nil {
					select {
					case <-p.ctx.Done():
						log.Debug("exiting")
						return
					default:
					}
					log.Error(common.NewError("failed to accept packet").Base(err))
					continue
				}
				p.relays.Add(1)
				go func(inbound tunnel.PacketConn) {
					defer p.relays.Done()
					defer inbound.Close()
					outbound, err := p.sink.DialPacket(nil)
					if err != nil {
						log.Error(common.NewError("proxy failed to dial packet").Base(err))
						return
					}
					defer outbound.Close()
					errChan := make(chan error, 2)
					p.relays.Add(2)
					copyPacket := func(a, b tunnel.PacketConn) {
						defer p.relays.Done()
						for {
							buf := make([]byte, MaxPacketSize)
							n, metadata, err := a.ReadWithMetadata(buf)
							if err != nil {
								errChan <- err
								return
							}
							if n == 0 {
								errChan <- nil
								return
							}
							_, err = b.WriteWithMetadata(buf[:n], metadata)
							if err != nil {
								errChan <- err
								return
							}
						}
					}
					go copyPacket(inbound, outbound)
					go copyPacket(outbound, inbound)
					select {
					case err = <-errChan:
						if err != nil {
							log.Error(err)
						}
					case <-p.ctx.Done():
						log.Debug("shutting down packet relay")
					}
					log.Debug("packet relay ends")
				}(inbound)
			}
		}(source)
	}
}

func NewProxy(ctx context.Context, cancel context.CancelFunc, sources []tunnel.Server, sink tunnel.Client) *Proxy {
	return &Proxy{
		sources: sources,
		sink:    sink,
		ctx:     ctx,
		cancel:  cancel,
	}
}

type Creator func(ctx context.Context) (*Proxy, error)

var creators = make(map[string]Creator)

func RegisterProxyCreator(name string, creator Creator) {
	creators[name] = creator
}

func NewProxyFromConfigData(data []byte, isJSON bool) (*Proxy, error) {
	// create a unique context for each proxy instance to avoid duplicated authenticator
	ctx := context.WithValue(context.Background(), Name+"_ID", rand.Int())
	var err error
	if isJSON {
		ctx, err = config.WithJSONConfig(ctx, data)
		if err != nil {
			return nil, err
		}
	} else {
		ctx, err = config.WithYAMLConfig(ctx, data)
		if err != nil {
			return nil, err
		}
	}
	cfg := config.FromContext(ctx, Name).(*Config)
	create, ok := creators[strings.ToUpper(cfg.RunType)]
	if !ok {
		return nil, common.NewError("unknown proxy type: " + cfg.RunType)
	}
	log.SetLogLevel(log.LogLevel(cfg.LogLevel))
	if cfg.LogFile != "" {
		file, err := os.OpenFile(cfg.LogFile, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return nil, common.NewError("failed to open log file").Base(err)
		}
		log.SetOutput(file)
	}
	return create(ctx)
}

// StartRoutingControl 为具备用户路由的服务端启动私有控制接口；普通客户端不创建接口。
func (p *Proxy) StartRoutingControl(path string, isJSON bool) (io.Closer, error) {
	control, ok := p.sink.(interface {
		StartRoutingControl(string, bool) (io.Closer, error)
	})
	if !ok {
		return nil, nil
	}
	return control.StartRoutingControl(path, isJSON)
}

// closeAuthenticators 根据代理实例身份释放资源，避免并行关闭时提前关闭另一个代理的数据库。
func (p *Proxy) closeAuthenticators() {
	id := p.ctx.Value(Name + "_ID")
	statistic.CloseAuthenticators(func(ctx context.Context) bool {
		if id == nil {
			return ctx == p.ctx
		}
		return ctx.Value(Name+"_ID") == id
	})
}
