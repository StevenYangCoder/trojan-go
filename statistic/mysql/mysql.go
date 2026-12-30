package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"

	driver "github.com/go-sql-driver/mysql"
	"github.com/p4gefau1t/trojan-go/config"
	"github.com/p4gefau1t/trojan-go/internal/trafficstats"
	"github.com/p4gefau1t/trojan-go/log"
	"github.com/p4gefau1t/trojan-go/statistic"
	"github.com/p4gefau1t/trojan-go/statistic/memory"
)

const Name = "MYSQL"

// Authenticator 同时维护认证缓存及按真实收发分钟归属的流量增量。
type Authenticator struct {
	// Authenticator 保留原有认证、限速及实时统计接口。
	*memory.Authenticator
	// db 是本实例持有的数据库连接池。
	db *sql.DB
	// store 在同一事务内写入历史及累计量。
	store trafficstats.Store
	// recorder 接收所有已有用户连接的增量。
	recorder trafficstats.Recorder
	// updateDuration 控制数据库刷新频率，不改变一分钟分桶。
	updateDuration time.Duration
	// ctx 随代理停止而取消。
	ctx context.Context
	// cancel 停止后台刷新。
	cancel context.CancelFunc
	// done 表示后台循环已退出。
	done chan struct{}
	// closeOnce 保证最终刷新只执行一次。
	closeOnce sync.Once
	// pending 保存失败批次，成功提交之前不丢弃。
	pending []trafficstats.Point
	// writer 是幂等写入标识。
	writer string
	// sequence 是已成功写入的批次号。
	sequence uint64
	// bindings 记录当前凭据对应的稳定用户 ID。
	bindings map[string]uint64
}

// flush 按小批次重试，提交结果不明确时复用同一序号防止重复累计。
func (a *Authenticator) flush(ctx context.Context) error {
	if len(a.pending) == 0 {
		a.pending = a.recorder.Drain()
	}
	for len(a.pending) > 0 {
		n := len(a.pending)
		if n > 200 {
			n = 200
		}
		if err := a.store.WriteBatch(ctx, a.writer, a.sequence+1, a.pending[:n], time.Now()); err != nil {
			return err
		}
		a.sequence++
		a.pending = a.pending[n:]
	}
	return nil
}

// refresh 先完整读取账号快照，再更新认证缓存，连接始终使用创建时绑定的用户 ID。
func (a *Authenticator) refresh(ctx context.Context) error {
	rows, err := a.db.QueryContext(ctx, "SELECT id,password,quota,download,upload FROM users")
	if err != nil {
		return err
	}
	next := make(map[string]uint64)
	for rows.Next() {
		var id, download, upload uint64
		var hash string
		var quota int64
		if err = rows.Scan(&id, &hash, &quota, &download, &upload); err != nil {
			rows.Close()
			return err
		}
		if quota < 0 || download <= uint64(quota) && upload < uint64(quota)-download {
			if _, exists := next[hash]; exists {
				rows.Close()
				return fmt.Errorf("数据库存在重复认证凭据，无法确定统计归属")
			}
			next[hash] = id
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, user := range a.ListUsers() {
		id, ok := next[user.Hash()]
		if !ok || a.bindings[user.Hash()] != id {
			a.DelUser(user.Hash())
		}
	}
	for hash, id := range next {
		a.AddUser(hash)
		_, user := a.AuthUser(hash)
		// 回调捕获 ID，密码变更或删除账号后，旧连接不会错误记入新账号。
		uid := id
		user.(*memory.User).SetTrafficObserver(func(sent, recv int) {
			var upload, download uint64
			if recv > 0 {
				upload = uint64(recv)
			}
			if sent > 0 {
				download = uint64(sent)
			}
			a.recorder.Add(uid, time.Now(), upload, download)
		})
	}
	a.bindings = next
	return nil
}

// updater 定期提交非零增量，数据库失败时保留待提交内容。
func (a *Authenticator) updater() {
	defer close(a.done)
	ticker := time.NewTicker(a.updateDuration)
	defer ticker.Stop()
	cleanup := time.NewTicker(time.Minute)
	defer cleanup.Stop()
	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
			if err := a.flush(ctx); err != nil {
				log.Error("写入流量统计失败，将重试：", err)
			}
			if err := a.refresh(ctx); err != nil {
				log.Error("刷新认证缓存失败：", err)
			}
			// 只重置实时计数器，历史采集不依赖它的值。
			for _, user := range a.ListUsers() {
				user.ResetTraffic()
			}
			cancel()
		case <-cleanup.C:
			ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
			if _, err := a.store.Cleanup(ctx, time.Now(), 10); err != nil {
				log.Error("清理过期流量统计失败：", err)
			}
			cancel()
		}
	}
}

// Close 等待后台退出后提交剩余流量，避免正常关闭丢失最后一个刷新周期。
func (a *Authenticator) Close() error {
	var result error
	a.closeOnce.Do(func() {
		a.cancel()
		<-a.done
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		result = a.flush(ctx)
		if result == nil {
			result = a.flush(ctx)
		}
		if result != nil {
			log.Error("最终流量刷新失败：", result)
		}
		a.db.Close()
	})
	return result
}

// connectDatabase 使用驱动生成带连接超时的 DSN，支持密码中的特殊字符。
func connectDatabase(driverName, username, password, ip string, port int, dbName string) (*sql.DB, error) {
	cfg := driver.NewConfig()
	cfg.User = username
	cfg.Passwd = password
	cfg.Net = "tcp"
	cfg.Addr = net.JoinHostPort(ip, strconv.Itoa(port))
	cfg.DBName = dbName
	cfg.Timeout = 5 * time.Second
	cfg.ReadTimeout = 10 * time.Second
	cfg.WriteTimeout = 10 * time.Second
	return sql.Open(driverName, cfg.FormatDSN())
}

// NewAuthenticator 在接收连接之前初始化统计表及稳定用户绑定。
func NewAuthenticator(ctx context.Context) (statistic.Authenticator, error) {
	cfg := config.FromContext(ctx, Name).(*Config)
	db, err := connectDatabase("mysql", cfg.MySQL.Username, cfg.MySQL.Password, cfg.MySQL.ServerHost, cfg.MySQL.ServerPort, cfg.MySQL.Database)
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			db.Close()
		}
	}()
	store := trafficstats.Store{DB: db}
	setup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err = store.Ensure(setup); err != nil {
		return nil, err
	}
	if err = store.StartCollection(setup, time.Now()); err != nil {
		return nil, err
	}
	mem, err := memory.NewAuthenticator(ctx)
	if err != nil {
		return nil, err
	}
	writer, err := trafficstats.NewWriterID()
	if err != nil {
		return nil, err
	}
	child, stop := context.WithCancel(ctx)
	rate := time.Duration(cfg.MySQL.CheckRate) * time.Second
	if rate <= 0 {
		rate = 30 * time.Second
	}
	if rate > time.Minute {
		rate = time.Minute
	}
	a := &Authenticator{Authenticator: mem.(*memory.Authenticator), db: db, store: store, ctx: child, cancel: stop, done: make(chan struct{}), writer: writer, updateDuration: rate, bindings: make(map[string]uint64)}
	if err = a.refresh(setup); err != nil {
		stop()
		return nil, err
	}
	success = true
	go a.updater()
	return a, nil
}

// init 注册 MySQL 认证实现。
func init() { statistic.RegisterAuthenticatorCreator(Name, NewAuthenticator) }
