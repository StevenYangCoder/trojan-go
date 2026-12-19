package trafficstats

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Recorder 在流量发生时分桶，不依赖累计量差值或数据库刷新时刻。
type Recorder struct {
	// mu 保护稀疏增量表，持锁期间不进行数据库操作。
	mu sync.Mutex
	// pending 只包含有实际流量的用户分钟。
	pending map[[2]uint64]Point
}

// Add 在实际网络读写时记录客户端视角的上传和下载。
func (r *Recorder) Add(userID uint64, at time.Time, upload, download uint64) {
	if userID == 0 || upload == 0 && download == 0 {
		return
	}
	minute := Bucket(at.Unix(), 60)
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.pending == nil {
		r.pending = make(map[[2]uint64]Point)
	}
	key := [2]uint64{userID, uint64(minute)}
	p := r.pending[key]
	p.UserID = userID
	p.Start = minute
	p.Upload += upload
	p.Download += download
	r.pending[key] = p
}

// Drain 原子取出当前增量，新流量立即进入新的内存表。
func (r *Recorder) Drain() []Point {
	r.mu.Lock()
	pending := r.pending
	r.pending = nil
	r.mu.Unlock()
	rows := make([]Point, 0, len(pending))
	for _, p := range pending {
		rows = append(rows, p)
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].UserID == rows[j].UserID {
			return rows[i].Start < rows[j].Start
		}
		return rows[i].UserID < rows[j].UserID
	})
	return rows
}

// NewWriterID 为本进程产生独立幂等流标识，数据库只保留一个序号水位。
func NewWriterID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(id[:]), nil
}

// WriteBatch 同一事务更新累计量、分钟明细与小时/天预汇总，重试同一序号不会重复累加。
func (s Store) WriteBatch(ctx context.Context, writer string, sequence uint64, rows []Point, now time.Time) error {
	if len(writer) != 32 || sequence == 0 {
		return fmt.Errorf("无效的统计写入标识")
	}
	active := false
	for _, p := range rows {
		if p.UserID > 0 && (p.Upload > 0 || p.Download > 0) {
			active = true
			break
		}
	}
	if !active {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// 设置行锁确保缩短保存期和过期清理不会与迟到写入交错。
	var cfg Settings
	if err = tx.QueryRowContext(ctx, `SELECT retention_days,purged_before FROM trojan_traffic_settings WHERE id=1 FOR UPDATE`).Scan(&cfg.Days, &cfg.Purged); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `INSERT IGNORE INTO trojan_traffic_writers (writer_id) VALUES (?)`, writer); err != nil {
		return err
	}
	var last uint64
	if err = tx.QueryRowContext(ctx, `SELECT last_sequence FROM trojan_traffic_writers WHERE writer_id=? FOR UPDATE`, writer).Scan(&last); err != nil {
		return err
	}
	if sequence <= last {
		return tx.Commit()
	}
	if sequence != last+1 {
		return fmt.Errorf("统计批次顺序不连续")
	}
	cutoff := cfg.Cutoff(now)
	for _, p := range rows {
		if p.UserID == 0 || p.Upload == 0 && p.Download == 0 {
			continue
		}
		// 账户累计量与历史保存策略相互独立，清理历史不改变配额计数。
		if _, err = tx.ExecContext(ctx, `UPDATE users SET upload=upload+?,download=download+? WHERE id=?`, p.Upload, p.Download, p.UserID); err != nil {
			return err
		}
		for _, grain := range []int64{60, 3600, 86400} {
			bucket := Bucket(p.Start, grain)
			if bucket < cutoff {
				continue
			}
			table := tableFor(grain)
			if _, err = tx.ExecContext(ctx, `INSERT INTO `+table+` (user_id,bucket_start,upload_bytes,download_bytes) VALUES (?,?,?,?) ON DUPLICATE KEY UPDATE upload_bytes=upload_bytes+VALUES(upload_bytes),download_bytes=download_bytes+VALUES(download_bytes)`, p.UserID, bucket, p.Upload, p.Download); err != nil {
				return err
			}
		}
	}
	if _, err = tx.ExecContext(ctx, `UPDATE trojan_traffic_writers SET last_sequence=? WHERE writer_id=?`, sequence, writer); err != nil {
		return err
	}
	return tx.Commit()
}

// tableFor 只返回白名单中的统计表名，不接收任意 SQL 标识符。
func tableFor(grain int64) string {
	switch grain {
	case 3600:
		return "trojan_traffic_hour"
	case 86400:
		return "trojan_traffic_day"
	default:
		return "trojan_traffic_minute"
	}
}
