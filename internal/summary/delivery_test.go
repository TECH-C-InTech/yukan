package summary

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"yukan/internal/state"
)

const testLockTTL = 20 * time.Minute

var (
	errCrashed = errors.New("process crashed")
	errBoom    = errors.New("boom")
)

func twoHighlights() (string, error) {
	return `[
		{"title":"first","emoji":"","description":"d1","link":"https://discord.com/channels/1/2/3","color":""},
		{"title":"second","emoji":"","description":"d2","link":"https://discord.com/channels/1/2/4","color":""}
	]`, nil
}

var wantPosts = []string{"[**夕刊**] 2026年12月12日", "first", "second"}

type world struct {
	t               *testing.T
	now             time.Time
	memory          *state.Memory
	posts           []string
	collectorCalls  int
	summarizerCalls int
	summarize       func() (string, error)
	messages        int
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		t:         t,
		now:       time.Date(2026, 12, 12, 10, 0, 30, 0, time.UTC),
		summarize: twoHighlights,
		messages:  1,
	}
	w.memory = state.NewMemory(testLockTTL, func() time.Time { return w.now })
	return w
}

func (w *world) openStore() *state.Store {
	w.t.Helper()
	store, err := w.memory.Open()
	if err != nil {
		w.t.Fatalf("Open error = %v", err)
	}
	return store
}

func (w *world) load(key string) *state.Record {
	w.t.Helper()
	record, _, err := w.openStore().Load(w.t.Context(), key)
	if err != nil {
		w.t.Fatalf("Load error = %v", err)
	}
	return record
}

type process struct {
	world      *world
	store      EditionStore
	crashAfter string
	failPostAt int
	dead       bool
	notifier   *fakeNotifier
}

func (w *world) newProcess() *process {
	return &process{world: w, store: w.openStore(), notifier: &fakeNotifier{}}
}

func (p *process) did(event string) {
	if event == p.crashAfter {
		p.dead = true
	}
}

func (p *process) Lock(ctx context.Context, key string) (func(context.Context) error, bool, error) {
	if p.dead {
		return nil, false, errCrashed
	}
	unlock, ok, err := p.store.Lock(ctx, key)
	if err != nil || !ok {
		return unlock, ok, err
	}
	p.did("lock")
	return func(ctx context.Context) error {
		if p.dead {
			return nil
		}
		return unlock(ctx)
	}, true, nil
}

func (p *process) Load(ctx context.Context, key string) (*state.Record, int64, error) {
	if p.dead {
		return nil, 0, errCrashed
	}
	return p.store.Load(ctx, key)
}

func (p *process) Save(ctx context.Context, key string, record state.Record, generation int64) (int64, error) {
	if p.dead {
		return 0, errCrashed
	}
	next, err := p.store.Save(ctx, key, record, generation)
	if err != nil {
		return 0, err
	}
	event := "save:" + string(record.Status)
	if record.Status == state.StatusPosting {
		event = fmt.Sprintf("%s:%d", event, len(record.Messages))
	}
	p.did(event)
	return next, nil
}

func (p *process) Collect(_ context.Context, _, _ string, _ Edition) (CollectorResult, error) {
	if p.dead {
		return CollectorResult{}, errCrashed
	}
	p.world.collectorCalls++
	if p.world.messages == 0 {
		return CollectorResult{FallbackText: "静かな一日"}, nil
	}
	return CollectorResult{Digests: testDigests, TotalMessages: p.world.messages}, nil
}

func (p *process) Summarize(_ context.Context, _ string) (string, error) {
	if p.dead {
		return "", errCrashed
	}
	p.world.summarizerCalls++
	return p.world.summarize()
}

func (p *process) Post(_ context.Context, _, content string, embed *discordgo.MessageEmbed) (string, error) {
	if p.dead {
		return "", errCrashed
	}
	if p.failPostAt != 0 && len(p.world.posts)+1 == p.failPostAt {
		return "", errBoom
	}
	text := content
	if embed != nil {
		text = embed.Title
	}
	p.world.posts = append(p.world.posts, text)
	p.did(fmt.Sprintf("post:%d", len(p.world.posts)))
	return fmt.Sprintf("message-%d", len(p.world.posts)), nil
}

func (p *process) run(req Request) (Result, error) {
	service := &Service{
		Collector:  p,
		Summarizer: p,
		Publisher:  p,
		Store:      p,
		Notifier:   p.notifier,
		Config:     Config{MessageCharBudget: 1800, MaxHighlights: 3, MaxAttempts: 1},
		Oddity:     func() bool { return false },
		Backoff:    func(int) time.Duration { return 0 },
	}
	return service.Run(p.world.t.Context(), req)
}

var (
	prodRequest = Request{Edition: testEdition, TargetName: "prod", GuildID: "g", ChannelID: "ch1"}
	prodKey     = "prod/2026-12-12"
)

func TestRunPostsOnceAndRecordsMessages(t *testing.T) {
	w := newWorld(t)

	result, err := w.newProcess().run(prodRequest)
	if err != nil {
		t.Fatalf("Run error = %v", err)
	}
	if !result.Posted {
		t.Error("result should be posted")
	}
	if !slices.Equal(w.posts, wantPosts) {
		t.Errorf("posts = %q, want %q", w.posts, wantPosts)
	}

	record := w.load(prodKey)
	if record == nil || record.Status != state.StatusPosted {
		t.Fatalf("record = %+v, want posted", record)
	}
	wantMessages := []state.Message{
		{Kind: state.KindHeader, Index: 0, ID: "message-1"},
		{Kind: state.KindEmbed, Index: 0, ID: "message-2"},
		{Kind: state.KindEmbed, Index: 1, ID: "message-3"},
	}
	if !slices.Equal(record.Messages, wantMessages) {
		t.Errorf("messages = %+v, want %+v", record.Messages, wantMessages)
	}

	if _, ok, err := w.openStore().Lock(t.Context(), prodKey); err != nil || !ok {
		t.Errorf("lock should be released after the run (ok = %v, err = %v)", ok, err)
	}
}

func TestRunSecondRunDoesNothing(t *testing.T) {
	w := newWorld(t)

	if _, err := w.newProcess().run(prodRequest); err != nil {
		t.Fatalf("first Run error = %v", err)
	}
	second := w.newProcess()
	result, err := second.run(prodRequest)
	if err != nil {
		t.Fatalf("second Run error = %v", err)
	}
	if result.Posted {
		t.Error("second run should not report a post")
	}
	if !slices.Equal(w.posts, wantPosts) {
		t.Errorf("posts = %q, want %q", w.posts, wantPosts)
	}
	if w.collectorCalls != 1 || w.summarizerCalls != 1 {
		t.Errorf("collector = %d, summarizer = %d, want 1 and 1", w.collectorCalls, w.summarizerCalls)
	}
	if len(second.notifier.errors) != 0 {
		t.Errorf("unexpected error notifications: %v", second.notifier.errors)
	}
}

func TestRunDoesNothingWhileAnotherExecutionHoldsLock(t *testing.T) {
	w := newWorld(t)
	if _, ok, err := w.openStore().Lock(t.Context(), prodKey); err != nil || !ok {
		t.Fatalf("Lock ok = %v, err = %v", ok, err)
	}

	result, err := w.newProcess().run(prodRequest)
	if err != nil {
		t.Fatalf("Run error = %v", err)
	}
	if result.Posted || len(w.posts) != 0 || w.collectorCalls != 0 {
		t.Errorf("posted = %v, posts = %q, collector = %d, want nothing done", result.Posted, w.posts, w.collectorCalls)
	}
}

func TestRunResumesFromGeneratedWithoutSummarizing(t *testing.T) {
	w := newWorld(t)
	saved := state.Record{
		Status: state.StatusGenerated,
		Summary: state.Summary{
			Content: "saved header",
			Embeds:  []*discordgo.MessageEmbed{{Title: "saved embed"}},
		},
	}
	if _, err := w.openStore().Save(t.Context(), prodKey, saved, 0); err != nil {
		t.Fatalf("Save error = %v", err)
	}

	if _, err := w.newProcess().run(prodRequest); err != nil {
		t.Fatalf("Run error = %v", err)
	}
	if want := []string{"saved header", "saved embed"}; !slices.Equal(w.posts, want) {
		t.Errorf("posts = %q, want %q", w.posts, want)
	}
	if w.collectorCalls != 0 || w.summarizerCalls != 0 {
		t.Errorf("collector = %d, summarizer = %d, want 0 and 0", w.collectorCalls, w.summarizerCalls)
	}
}

func TestRunKeepsStatePerRunID(t *testing.T) {
	w := newWorld(t)
	first, second := prodRequest, prodRequest
	first.RunID, second.RunID = "exec-1", "exec-2"

	for _, req := range []Request{first, second} {
		if _, err := w.newProcess().run(req); err != nil {
			t.Fatalf("Run error = %v", err)
		}
	}
	if len(w.posts) != 2*len(wantPosts) {
		t.Errorf("posts = %q, want each execution to post", w.posts)
	}
	if w.load(prodKey) != nil {
		t.Error("state shared per edition should not be written")
	}
	if record := w.load(prodKey + "/exec-1"); record == nil || record.Status != state.StatusPosted {
		t.Errorf("record for exec-1 = %+v, want posted", record)
	}
}

func TestRunNoMessagesSavesNothing(t *testing.T) {
	w := newWorld(t)
	w.messages = 0

	p := w.newProcess()
	result, err := p.run(prodRequest)
	if err != nil {
		t.Fatalf("Run error = %v", err)
	}
	if result.Posted || len(w.posts) != 0 {
		t.Error("nothing should be posted when there are no messages")
	}
	if len(p.notifier.errors) != 0 {
		t.Errorf("no messages is not an error: %v", p.notifier.errors)
	}
	if w.load(prodKey) != nil {
		t.Error("state should not be saved")
	}
}

func TestRunNoHighlightsFailsAndCanBeRetried(t *testing.T) {
	w := newWorld(t)
	w.summarize = func() (string, error) { return "", errBoom }

	p := w.newProcess()
	if _, err := p.run(prodRequest); !errors.Is(err, errNoHighlights) {
		t.Fatalf("Run error = %v, want errNoHighlights", err)
	}
	if len(w.posts) != 0 || len(p.notifier.errors) == 0 {
		t.Errorf("posts = %q, errors = %v", w.posts, p.notifier.errors)
	}

	w.summarize = twoHighlights
	if _, err := w.newProcess().run(prodRequest); err != nil {
		t.Fatalf("retry Run error = %v", err)
	}
	if !slices.Equal(w.posts, wantPosts) {
		t.Errorf("posts = %q, want %q", w.posts, wantPosts)
	}
}

func TestRunPostFailureIsNotRepostedByNextRun(t *testing.T) {
	w := newWorld(t)

	failing := w.newProcess()
	failing.failPostAt = 2
	if _, err := failing.run(prodRequest); !errors.Is(err, errBoom) {
		t.Fatalf("Run error = %v, want errBoom", err)
	}
	if record := w.load(prodKey); record == nil || record.Status != state.StatusPosting || len(record.Messages) != 1 {
		t.Fatalf("record = %+v, want posting with 1 message", record)
	}

	next := w.newProcess()
	if _, err := next.run(prodRequest); !errors.Is(err, errPostingIncomplete) {
		t.Fatalf("next Run error = %v, want errPostingIncomplete", err)
	}
	if want := wantPosts[:1]; !slices.Equal(w.posts, want) {
		t.Errorf("posts = %q, want %q", w.posts, want)
	}
	if len(next.notifier.errors) == 0 {
		t.Error("operators should be notified")
	}
}

func TestRunCrashAtEachPoint(t *testing.T) {
	tests := []struct {
		name       string
		crashAfter string
		wantErr    error
		wantPosts  []string
		wantStatus state.Status
	}{
		{"ロックを取った直後", "lock", nil, wantPosts, state.StatusPosted},
		{"要約を保存した直後", "save:generated", nil, wantPosts, state.StatusPosted},
		{"posting を保存した直後", "save:posting:0", errPostingIncomplete, nil, state.StatusPosting},
		{"見出しを投稿した直後", "post:1", errPostingIncomplete, wantPosts[:1], state.StatusPosting},
		{"見出しの ID を記録した直後", "save:posting:1", errPostingIncomplete, wantPosts[:1], state.StatusPosting},
		{"embed を1件投稿した直後", "post:2", errPostingIncomplete, wantPosts[:2], state.StatusPosting},
		{"最後の embed を投稿した直後", "post:3", errPostingIncomplete, wantPosts, state.StatusPosting},
		{"全部投稿して posted にする前", "save:posting:3", nil, wantPosts, state.StatusPosted},
		{"posted を保存した直後", "save:posted", nil, wantPosts, state.StatusPosted},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)

			crashing := w.newProcess()
			crashing.crashAfter = tt.crashAfter
			_, _ = crashing.run(prodRequest)
			if !crashing.dead {
				t.Fatalf("the run never reached %q", tt.crashAfter)
			}
			postsAtCrash := len(w.posts)

			w.now = w.now.Add(testLockTTL - time.Second)
			if _, err := w.newProcess().run(prodRequest); err != nil {
				t.Fatalf("Run within lock TTL error = %v", err)
			}
			if len(w.posts) != postsAtCrash {
				t.Fatalf("posts = %q, want nothing posted while the lock is held", w.posts)
			}

			w.now = w.now.Add(time.Minute)
			for attempt := range 2 {
				if _, err := w.newProcess().run(prodRequest); !errors.Is(err, tt.wantErr) {
					t.Fatalf("rerun %d error = %v, want %v", attempt+1, err, tt.wantErr)
				}
			}

			if !slices.Equal(w.posts, tt.wantPosts) {
				t.Errorf("posts = %q, want %q", w.posts, tt.wantPosts)
			}
			if w.summarizerCalls > 1 {
				t.Errorf("summarizer calls = %d, want at most 1", w.summarizerCalls)
			}
			if record := w.load(prodKey); record == nil || record.Status != tt.wantStatus {
				t.Errorf("record = %+v, want status %s", record, tt.wantStatus)
			}
		})
	}
}

type failingStore struct {
	failAt string
	inner  EditionStore
}

func (f *failingStore) Lock(ctx context.Context, key string) (func(context.Context) error, bool, error) {
	if f.failAt == "lock" {
		return nil, false, errBoom
	}
	return f.inner.Lock(ctx, key)
}

func (f *failingStore) Load(ctx context.Context, key string) (*state.Record, int64, error) {
	if f.failAt == "load" {
		return nil, 0, errBoom
	}
	return f.inner.Load(ctx, key)
}

func (f *failingStore) Save(ctx context.Context, key string, record state.Record, generation int64) (int64, error) {
	if f.failAt == "save" {
		return 0, errBoom
	}
	return f.inner.Save(ctx, key, record, generation)
}

func TestRunDoesNotPostWhenStoreFails(t *testing.T) {
	for _, failAt := range []string{"lock", "load", "save"} {
		t.Run(failAt, func(t *testing.T) {
			w := newWorld(t)
			p := w.newProcess()
			p.store = &failingStore{failAt: failAt, inner: p.store}

			if _, err := p.run(prodRequest); !errors.Is(err, errBoom) {
				t.Fatalf("Run error = %v, want errBoom", err)
			}
			if len(w.posts) != 0 {
				t.Errorf("posts = %q, want nothing posted", w.posts)
			}
			if len(p.notifier.errors) == 0 {
				t.Error("operators should be notified")
			}
		})
	}
}

func TestRunRequiresStore(t *testing.T) {
	service := newTestService(&fakeCollector{}, &fakeSummarizer{}, &fakeNotifier{})
	if _, err := service.Run(t.Context(), prodRequest); err == nil {
		t.Error("Run should fail without a store")
	}
}
