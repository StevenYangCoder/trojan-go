// Package trafficstats 保存稀疏分钟流量及增量小时、天汇总，供内核和管理端使用。
package trafficstats

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrConflict 表示设置已由另一个页面修改。
var ErrConflict = errors.New("统计设置已更新，请刷新后重试")

// Store 使用现有 MySQL 数据库，不修改 users 表结构。
type Store struct {
	// DB 是调用方负责关闭的连接池。
	DB *sql.DB
}

// Point 是一个非零时间桶，字节数以字符串序列化防止浏览器丢失整数精度。
type Point struct {
	// UserID 是稳定的数据库用户 ID。
	UserID uint64 `json:"-"`
	// Start 是 UTC Unix 秒表示的区间起点。
	Start int64 `json:"start"`
	// Upload 是客户端上传字节数。
	Upload uint64 `json:"upload_bytes,string"`
	// Download 是客户端下载字节数。
	Download uint64 `json:"download_bytes,string"`
}

// Settings 是全局保存策略及可用历史边界。
type Settings struct {
	// Days 是分钟及汇总数据保存天数。
	Days int `json:"retention_days"`
	// Version 防止并发覆盖设置。
	Version uint64 `json:"version"`
	// Started 是采集首次开启时间，零表示内核尚未开始采集。
	Started int64 `json:"collection_started_at"`
	// Purged 是不可恢复的历史截止水位，延长保存时间不回退它。
	Purged int64 `json:"purged_before"`
}

// Bucket 将时间归档到指定粒度；天边界统一使用北京时间零点。
func Bucket(timestamp, grain int64) int64 {
	offset := int64(0)
	if grain == 86400 {
		offset = 8 * 3600
	}
	return (timestamp+offset)/grain*grain - offset
}

// Ensure 仅创建统计专用表，兼容已有用户记录、额外字段和账号。
func (s Store) Ensure(ctx context.Context) error {
	// users 必须支持事务；不擅自转换旧表或改变历史用户数据。
	var engine string
	if err := s.DB.QueryRowContext(ctx, `SELECT ENGINE FROM information_schema.TABLES WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME='users'`).Scan(&engine); err != nil {
		return fmt.Errorf("读取用户表引擎失败：%w", err)
	}
	if engine != "InnoDB" {
		return fmt.Errorf("分钟统计需要 users 表使用 InnoDB，当前为 %s；未更改用户表", engine)
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS trojan_traffic_settings (id TINYINT UNSIGNED PRIMARY KEY, retention_days INT UNSIGNED NOT NULL DEFAULT 365, version BIGINT UNSIGNED NOT NULL DEFAULT 0, started_at BIGINT NOT NULL DEFAULT 0, purged_before BIGINT NOT NULL DEFAULT 0) ENGINE=InnoDB`,
		`INSERT IGNORE INTO trojan_traffic_settings (id) VALUES (1)`,
		`CREATE TABLE IF NOT EXISTS trojan_traffic_writers (writer_id CHAR(32) CHARACTER SET ascii COLLATE ascii_bin PRIMARY KEY, last_sequence BIGINT UNSIGNED NOT NULL DEFAULT 0) ENGINE=InnoDB`,
	}
	for _, table := range []string{"minute", "hour", "day"} {
		statements = append(statements, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS trojan_traffic_%s (user_id BIGINT UNSIGNED NOT NULL, bucket_start BIGINT NOT NULL, upload_bytes BIGINT UNSIGNED NOT NULL DEFAULT 0, download_bytes BIGINT UNSIGNED NOT NULL DEFAULT 0, PRIMARY KEY(user_id,bucket_start), KEY by_time(bucket_start)) ENGINE=InnoDB`, table))
	}
	for _, query := range statements {
		if _, err := s.DB.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("初始化统计表失败：%w", err)
		}
	}
	return nil
}

// StartCollection 只由实际采集内核标记启用时间，不伪造启用前历史。
func (s Store) StartCollection(ctx context.Context, now time.Time) error {
	_, err := s.DB.ExecContext(ctx, `UPDATE trojan_traffic_settings SET started_at=?,purged_before=GREATEST(purged_before,?) WHERE id=1 AND started_at=0`, Bucket(now.Unix(), 60), Bucket(now.Unix(), 60))
	return err
}

// Settings 读取当前全局策略。
func (s Store) Settings(ctx context.Context) (Settings, error) {
	var cfg Settings
	err := s.DB.QueryRowContext(ctx, `SELECT retention_days,version,started_at,purged_before FROM trojan_traffic_settings WHERE id=1`).Scan(&cfg.Days, &cfg.Version, &cfg.Started, &cfg.Purged)
	return cfg, err
}

// Cutoff 返回保存策略当前允许查询的分钟边界。
func (s Settings) Cutoff(now time.Time) int64 {
	cutoff := Bucket(now.Unix(), 60) - int64(s.Days)*86400
	if cutoff < s.Purged {
		cutoff = s.Purged
	}
	return cutoff
}

// SaveSettings 原子更改全局设置，缩短保存期立即推进不可恢复的查询水位。
func (s Store) SaveSettings(ctx context.Context, days int, version uint64, now time.Time) (Settings, error) {
	if days < 1 || days > 36500 {
		return Settings{}, fmt.Errorf("保存天数必须为 1 至 36500 的整数")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Settings{}, err
	}
	defer tx.Rollback()
	var cfg Settings
	if err = tx.QueryRowContext(ctx, `SELECT retention_days,version,started_at,purged_before FROM trojan_traffic_settings WHERE id=1 FOR UPDATE`).Scan(&cfg.Days, &cfg.Version, &cfg.Started, &cfg.Purged); err != nil {
		return cfg, err
	}
	if cfg.Version != version {
		return cfg, ErrConflict
	}
	cfg.Days = days
	cfg.Version++
	cfg.Purged = cfg.Cutoff(now)
	if _, err = tx.ExecContext(ctx, `UPDATE trojan_traffic_settings SET retention_days=?,version=?,purged_before=? WHERE id=1`, cfg.Days, cfg.Version, cfg.Purged); err != nil {
		return cfg, err
	}
	return cfg, tx.Commit()
}

// Cleanup 先推进查询水位，再有限批次物理清理，不触碰累计量或账号表。
func (s Store) Cleanup(ctx context.Context, now time.Time, batches int) (int64, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var cfg Settings
	if err = tx.QueryRowContext(ctx, `SELECT retention_days,purged_before FROM trojan_traffic_settings WHERE id=1 FOR UPDATE`).Scan(&cfg.Days, &cfg.Purged); err != nil {
		return 0, err
	}
	cutoff := cfg.Cutoff(now)
	if cutoff > cfg.Purged {
		if _, err = tx.ExecContext(ctx, `UPDATE trojan_traffic_settings SET purged_before=? WHERE id=1`, cutoff); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	var total int64
	for _, table := range []string{"minute", "hour", "day"} {
		for i := 0; i < batches; i++ {
			result, err := s.DB.ExecContext(ctx, `DELETE FROM trojan_traffic_`+table+` WHERE bucket_start<? LIMIT 1000`, cutoff)
			if err != nil {
				return total, err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return total, err
			}
			total += n
			if n < 1000 {
				break
			}
		}
	}
	return total, nil
}
