// Package state は夕刊の配信状態と実行のロックを保存する。
package state

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/bwmarrin/discordgo"
)

// Status は夕刊の配信がどこまで進んだかを表す。
type Status string

// 配信の進み具合。pending → generated → posting → posted の順に進む。
const (
	StatusPending   Status = "pending"
	StatusGenerated Status = "generated"
	StatusPosting   Status = "posting"
	StatusPosted    Status = "posted"
)

// 投稿したメッセージの種類。
const (
	KindHeader = "header"
	KindEmbed  = "embed"
)

// Summary は投稿する夕刊の中身を表す。
type Summary struct {
	Content string                    `json:"content"`
	Embeds  []*discordgo.MessageEmbed `json:"embeds"`
}

// Message は投稿済みのメッセージ1件を表す。
type Message struct {
	Kind  string `json:"kind"`
	Index int    `json:"index"`
	ID    string `json:"id"`
}

// Record は1つの夕刊の配信状態を表す。
type Record struct {
	Status            Status    `json:"status"`
	Summary           Summary   `json:"summary"`
	Messages          []Message `json:"messages"`
	PostingStartedAt  time.Time `json:"posting_started_at,omitzero"`
	DelayNotifiedAt   time.Time `json:"delay_notified_at,omitzero"`
	AbandonNotifiedAt time.Time `json:"abandon_notified_at,omitzero"`
	UpdatedAt         time.Time `json:"updated_at"`
}

var (
	errConflict = errors.New("object was modified by another execution")
	errNotFound = errors.New("object not found")
)

type objectMeta struct {
	generation int64
	created    time.Time
}

type objects interface {
	read(ctx context.Context, name string) ([]byte, objectMeta, error)
	write(ctx context.Context, name string, data []byte, generation int64) (int64, error)
	remove(ctx context.Context, name string, generation int64) error
}

// Store は配信状態とロックを読み書きする。
type Store struct {
	objects objects
	lockTTL time.Duration
	now     func() time.Time
	owner   string
}

func newStore(objs objects, lockTTL time.Duration, now func() time.Time) (*Store, error) {
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return nil, fmt.Errorf("failed to generate lock owner: %w", err)
	}
	return &Store{objects: objs, lockTTL: lockTTL, now: now, owner: hex.EncodeToString(token)}, nil
}

func lockName(key string) string  { return "locks/" + key }
func stateName(key string) string { return "editions/" + key + ".json" }

// Lock は key のロックを取る。他の実行が期限内のロックを持っていれば ok は false になる。
func (s *Store) Lock(ctx context.Context, key string) (unlock func(context.Context) error, ok bool, err error) {
	name := lockName(key)

	generation, err := s.objects.write(ctx, name, []byte(s.owner), 0)
	if err == nil {
		return s.unlocker(name, generation), true, nil
	}
	if !errors.Is(err, errConflict) {
		return nil, false, fmt.Errorf("failed to create lock: %w", err)
	}

	holder, meta, err := s.objects.read(ctx, name)
	if errors.Is(err, errNotFound) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("failed to read lock: %w", err)
	}
	if string(holder) == s.owner {
		return s.unlocker(name, meta.generation), true, nil
	}
	if s.now().Sub(meta.created) < s.lockTTL {
		return nil, false, nil
	}

	generation, err = s.objects.write(ctx, name, []byte(s.owner), meta.generation)
	if errors.Is(err, errConflict) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("failed to take over expired lock: %w", err)
	}
	slog.WarnContext(ctx, "took over expired lock", "key", key, "locked_at", meta.created)
	return s.unlocker(name, generation), true, nil
}

func (s *Store) unlocker(name string, generation int64) func(context.Context) error {
	return func(ctx context.Context) error {
		err := s.objects.remove(ctx, name, generation)
		if errors.Is(err, errNotFound) || errors.Is(err, errConflict) {
			return nil
		}
		return err
	}
}

// Load は key の配信状態を返す。まだ無ければ record は nil、generation は 0 になる。
func (s *Store) Load(ctx context.Context, key string) (record *Record, generation int64, err error) {
	data, meta, err := s.objects.read(ctx, stateName(key))
	if errors.Is(err, errNotFound) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("failed to read state: %w", err)
	}
	var rec Record
	if err := json.Unmarshal(data, &rec); err != nil {
		return nil, 0, fmt.Errorf("failed to decode state: %w", err)
	}
	return &rec, meta.generation, nil
}

// Save は generation を読んだときのまま変わっていない場合だけ配信状態を書き、新しい generation を返す。
func (s *Store) Save(ctx context.Context, key string, record Record, generation int64) (int64, error) {
	record.UpdatedAt = s.now()
	data, err := json.Marshal(record)
	if err != nil {
		return 0, fmt.Errorf("failed to encode state: %w", err)
	}
	next, err := s.objects.write(ctx, stateName(key), data, generation)
	if err != nil {
		return 0, fmt.Errorf("failed to write state: %w", err)
	}
	return next, nil
}
