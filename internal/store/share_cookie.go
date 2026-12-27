package store

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"database/sql"
	"errors"
	"strconv"
)

// Keep the web credential out of account config responses and OAuth refresh writes.
type ShareCookies struct {
	db   *DB
	aead cipher.AEAD
}

func NewShareCookies(db *DB, secret []byte) (*ShareCookies, error) {
	key := sha256.Sum256(append([]byte("litepan:115-share:"), secret...))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &ShareCookies{db, aead}, nil
}

func (s *ShareCookies) Set(ctx context.Context, id int64, value string) error {
	if value == "" {
		_, err := s.db.write.ExecContext(ctx, "DELETE FROM cli_share_cookies WHERE account_id=?", id)
		return err
	}
	sealed := s.aead.Seal(nil, nil, []byte(value), []byte(strconv.FormatInt(id, 10)))
	_, err := s.db.write.ExecContext(ctx, "INSERT INTO cli_share_cookies(account_id,ciphertext) VALUES(?,?) ON CONFLICT(account_id) DO UPDATE SET ciphertext=excluded.ciphertext", id, sealed)
	return err
}

func (s *ShareCookies) Get(ctx context.Context, id int64) (string, error) {
	var sealed []byte
	err := s.db.read.QueryRowContext(ctx, "SELECT ciphertext FROM cli_share_cookies WHERE account_id=?", id).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	raw, err := s.aead.Open(nil, nil, sealed, []byte(strconv.FormatInt(id, 10)))
	return string(raw), err
}
