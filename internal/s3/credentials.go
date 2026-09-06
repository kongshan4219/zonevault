package s3

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"zonevault/internal/idgen"
)

// Credential 是 s3_credentials 表一行的读出形态。AccessKeyID 是非敏感的,
// SecretAccessKey 明文只在 CreateCredential 的返回值里出现一次,不是这个
// 结构体的字段——防止有人以后不小心把 Credential 整个序列化进某个日志或
// 响应体,secret 就顺带泄露了。
type Credential struct {
	ID          uuid.UUID
	UserID      uuid.UUID
	AccessKeyID string
	Note        string
	CreatedAt   time.Time
	LastUsedAt  *time.Time
}

// accessKeyIDPrefix 只是为了在一串十六进制字符里一眼认出"这是 ZoneVault 自己
// 签发的密钥",没有协议层面的含义,不影响 SigV4 验签。
const accessKeyIDPrefix = "AKZV"
const accessKeyIDRandomBytes = 8 // 16 位十六进制,加前缀共 20 位
const secretAccessKeyBytes = 32  // 64 位十六进制,VARCHAR(64) 刚好放下

const maxCredentialNoteLength = 64

func newAccessKeyID() (string, error) {
	raw := make([]byte, accessKeyIDRandomBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate access key id: %w", err)
	}
	return accessKeyIDPrefix + strings.ToUpper(hex.EncodeToString(raw)), nil
}

func newSecretAccessKey() (string, error) {
	raw := make([]byte, secretAccessKeyBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("generate secret access key: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// ListCredentials 返回某用户的全部密钥,按创建时间倒序,不含 secret——列表
// 接口的响应形状里从来没有这一列(docs/slices/25-s3-endpoint-and-buckets.md
// §1.4),不是"有值但调用方不渲染"。
func (s *Service) ListCredentials(ctx context.Context, userID uuid.UUID) ([]Credential, error) {
	cfg, err := s.resolve()
	if err != nil {
		return nil, err
	}
	rows, err := cfg.db.QueryContext(ctx, fmt.Sprintf(
		"SELECT id, access_key_id, note, created_at, last_used_at FROM `%s` WHERE user_id = ? ORDER BY created_at DESC", cfg.credentialsTable),
		userID[:])
	if err != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("list credentials: %w", err)}
	}
	defer rows.Close()

	var items []Credential
	for rows.Next() {
		var c Credential
		var note sql.NullString
		var lastUsed sql.NullTime
		if err := rows.Scan(&c.ID, &c.AccessKeyID, &note, &c.CreatedAt, &lastUsed); err != nil {
			return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("list credentials scan: %w", err)}
		}
		c.UserID = userID
		c.Note = note.String
		if lastUsed.Valid {
			t := lastUsed.Time
			c.LastUsedAt = &t
		}
		items = append(items, c)
	}
	if err := rows.Err(); err != nil {
		return nil, &Error{Code: CodeInternal, Err: fmt.Errorf("list credentials rows: %w", err)}
	}
	return items, nil
}

// CreateCredential 生成一对新密钥并落库。secretAccessKey 只在这一次返回值
// 里明文出现,调用方(HTTP 层)必须原样透传给客户端后立刻丢弃,不能缓存或
// 记日志——之后再也没有任何接口会把它吐出来。
func (s *Service) CreateCredential(ctx context.Context, userID uuid.UUID, note string) (Credential, string, *Error) {
	note = strings.TrimSpace(note)
	if len([]rune(note)) > maxCredentialNoteLength {
		return Credential{}, "", invalidRequest("备注过长")
	}
	cfg, err := s.resolve()
	if err != nil {
		return Credential{}, "", &Error{Code: CodeInternal, Err: err}
	}

	// access_key_id 全局唯一,随机生成后极小概率撞上已有密钥,撞了就重新
	//生成一对再试,不向调用方暴露这个内部重试细节。
	const maxAttempts = 5
	for attempt := 0; attempt < maxAttempts; attempt++ {
		accessKeyID, genErr := newAccessKeyID()
		if genErr != nil {
			return Credential{}, "", &Error{Code: CodeInternal, Err: genErr}
		}
		secret, genErr := newSecretAccessKey()
		if genErr != nil {
			return Credential{}, "", &Error{Code: CodeInternal, Err: genErr}
		}

		now := cfg.now().UTC()
		var noteVal any
		if note != "" {
			noteVal = note
		}
		id := idgen.New()
		_, execErr := cfg.db.ExecContext(ctx, fmt.Sprintf(
			"INSERT INTO `%s` (id, user_id, access_key_id, secret_access_key, note, created_at) VALUES (?, ?, ?, ?, ?, ?)", cfg.credentialsTable),
			id[:], userID[:], accessKeyID, secret, noteVal, now)
		if execErr != nil {
			if isDuplicateKeyErr(execErr) {
				continue
			}
			return Credential{}, "", &Error{Code: CodeInternal, Err: fmt.Errorf("create credential: %w", execErr)}
		}
		return Credential{ID: id, UserID: userID, AccessKeyID: accessKeyID, Note: note, CreatedAt: now}, secret, nil
	}
	return Credential{}, "", &Error{Code: CodeInternal, Err: fmt.Errorf("access key id 连续 %d 次生成冲突", maxAttempts)}
}

// RevokeCredential 撤销一个密钥。id 不存在或不属于 userID 都返回
// CodeNotFound——和 files 包"存在但是别人的"视同"找不到"是同一个思路。
func (s *Service) RevokeCredential(ctx context.Context, userID, id uuid.UUID) *Error {
	cfg, err := s.resolve()
	if err != nil {
		return &Error{Code: CodeInternal, Err: err}
	}
	res, execErr := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"DELETE FROM `%s` WHERE id = ? AND user_id = ?", cfg.credentialsTable), id[:], userID[:])
	if execErr != nil {
		return &Error{Code: CodeInternal, Err: fmt.Errorf("revoke credential: %w", execErr)}
	}
	n, raErr := res.RowsAffected()
	if raErr != nil {
		return &Error{Code: CodeInternal, Err: raErr}
	}
	if n == 0 {
		return &Error{Code: CodeNotFound}
	}
	return nil
}

// LookupForAuth 供独立监听器上的 SigV4 验签使用:按 access_key_id 反查
// credential id、user_id 和 secret 明文。找不到时 found=false,不是 error。
func (s *Service) LookupForAuth(ctx context.Context, accessKeyID string) (id, userID uuid.UUID, secret string, found bool, err error) {
	cfg, cfgErr := s.resolve()
	if cfgErr != nil {
		return uuid.UUID{}, uuid.UUID{}, "", false, cfgErr
	}
	row := cfg.db.QueryRowContext(ctx, fmt.Sprintf(
		"SELECT id, user_id, secret_access_key FROM `%s` WHERE access_key_id = ?", cfg.credentialsTable), accessKeyID)
	if scanErr := row.Scan(&id, &userID, &secret); scanErr != nil {
		if errors.Is(scanErr, sql.ErrNoRows) {
			return uuid.UUID{}, uuid.UUID{}, "", false, nil
		}
		return uuid.UUID{}, uuid.UUID{}, "", false, fmt.Errorf("s3: lookup credential: %w", scanErr)
	}
	return id, userID, secret, true, nil
}

// TouchLastUsed 更新某密钥的最后使用时间。调用方(SigV4 验签成功之后)按
// 最佳努力处理这个调用的失败——不应该让一次统计更新失败拖垮真正的请求。
func (s *Service) TouchLastUsed(ctx context.Context, credentialID uuid.UUID) error {
	cfg, err := s.resolve()
	if err != nil {
		return err
	}
	if _, execErr := cfg.db.ExecContext(ctx, fmt.Sprintf(
		"UPDATE `%s` SET last_used_at = ? WHERE id = ?", cfg.credentialsTable),
		cfg.now().UTC(), credentialID[:]); execErr != nil {
		return fmt.Errorf("s3: touch last used: %w", execErr)
	}
	return nil
}
