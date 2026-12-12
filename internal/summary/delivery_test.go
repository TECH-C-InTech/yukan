package summary

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bwmarrin/discordgo"

	"yukan/internal/state"
)

const testLockTTL = 20 * time.Minute

const testBotID = "bot"

var (
	errCrashed = errors.New("process crashed")
	errBoom    = errors.New("boom")
)

type channelMessage struct {
	id       string
	content  string
	embed    *discordgo.MessageEmbed
	nonce    string
	authorID string
	postedAt time.Time
	inFlight bool
}

func twoHighlights() (string, error) {
	return `[
		{"title":"first","emoji":"","description":"d1","link":"https://discord.com/channels/1/2/3","color":""},
		{"title":"second","emoji":"","description":"d2","link":"https://discord.com/channels/1/2/4","color":""}
	]`, nil
}

var (
	wantPosts     = []string{"[**夕刊**] 2026年12月12日", "first", "second"}
	wantLatePosts = []string{"[**夕刊**] 2026年12月12日\n※ 通常より遅れて配信しました", "first", "second"}
)

type world struct {
	t               *testing.T
	now             time.Time
	memory          *state.Memory
	channel         []*channelMessage
	historyErr      error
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

func (w *world) posts() []string {
	var texts []string
	for _, message := range w.channel {
		if message.authorID != testBotID {
			continue
		}
		text := message.content
		if message.embed != nil {
			text = message.embed.Title
		}
		texts = append(texts, text)
	}
	return texts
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

func (p *process) Post(_ context.Context, _, content string, embed *discordgo.MessageEmbed, nonce string) (string, error) {
	if p.dead {
		return "", errCrashed
	}
	w := p.world
	for _, message := range w.channel {
		if message.authorID == testBotID && message.nonce == nonce {
			message.inFlight = false
			return message.id, nil
		}
	}
	if p.failPostAt != 0 && len(w.channel)+1 == p.failPostAt {
		return "", errBoom
	}
	message := &channelMessage{
		id:       fmt.Sprintf("message-%d", len(w.channel)+1),
		content:  content,
		embed:    embed,
		nonce:    nonce,
		authorID: testBotID,
		postedAt: w.now,
	}
	w.channel = append(w.channel, message)
	p.did(fmt.Sprintf("post:%d", len(w.channel)))
	return message.id, nil
}

func (p *process) PostedSince(_ context.Context, _, authorID string, since time.Time) ([]*discordgo.Message, error) {
	if p.dead {
		return nil, errCrashed
	}
	w := p.world
	if w.historyErr != nil {
		return nil, w.historyErr
	}
	var history []*discordgo.Message
	for _, message := range slices.Backward(w.channel) {
		if message.inFlight || message.authorID != authorID || message.postedAt.Before(since) {
			continue
		}
		posted := &discordgo.Message{ID: message.id, Content: message.content, Author: &discordgo.User{ID: message.authorID}}
		if message.embed != nil {
			posted.Embeds = []*discordgo.MessageEmbed{message.embed}
		}
		history = append(history, posted)
	}
	return history, nil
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
		Now:        func() time.Time { return p.world.now },
	}
	return service.Run(p.world.t.Context(), req)
}

var (
	prodRequest = Request{Edition: testEdition, TargetName: "prod", GuildID: "g", ChannelID: "ch1", BotID: testBotID}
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
	if !slices.Equal(w.posts(), wantPosts) {
		t.Errorf("posts = %q, want %q", w.posts(), wantPosts)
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
	if !slices.Equal(w.posts(), wantPosts) {
		t.Errorf("posts = %q, want %q", w.posts(), wantPosts)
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
	if result.Posted || len(w.posts()) != 0 || w.collectorCalls != 0 {
		t.Errorf("posted = %v, posts = %q, collector = %d, want nothing done", result.Posted, w.posts(), w.collectorCalls)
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
	if want := []string{"saved header", "saved embed"}; !slices.Equal(w.posts(), want) {
		t.Errorf("posts = %q, want %q", w.posts(), want)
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
	if len(w.posts()) != 2*len(wantPosts) {
		t.Errorf("posts = %q, want each execution to post", w.posts())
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
	if result.Posted || len(w.posts()) != 0 {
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
	if len(w.posts()) != 0 || len(p.notifier.errors) == 0 {
		t.Errorf("posts = %q, errors = %v", w.posts(), p.notifier.errors)
	}

	w.summarize = twoHighlights
	if _, err := w.newProcess().run(prodRequest); err != nil {
		t.Fatalf("retry Run error = %v", err)
	}
	if !slices.Equal(w.posts(), wantPosts) {
		t.Errorf("posts = %q, want %q", w.posts(), wantPosts)
	}
}

func TestRunPostFailureIsCompletedByNextRun(t *testing.T) {
	w := newWorld(t)

	failing := w.newProcess()
	failing.failPostAt = 2
	if _, err := failing.run(prodRequest); !errors.Is(err, errBoom) {
		t.Fatalf("Run error = %v, want errBoom", err)
	}
	if record := w.load(prodKey); record == nil || record.Status != state.StatusPosting || len(record.Messages) != 1 {
		t.Fatalf("record = %+v, want posting with 1 message", record)
	}

	if _, err := w.newProcess().run(prodRequest); err != nil {
		t.Fatalf("next Run error = %v", err)
	}
	if !slices.Equal(w.posts(), wantPosts) {
		t.Errorf("posts = %q, want %q", w.posts(), wantPosts)
	}
	if record := w.load(prodKey); record == nil || record.Status != state.StatusPosted {
		t.Errorf("record = %+v, want posted", record)
	}
}

func TestRunCrashAtEachPoint(t *testing.T) {
	tests := []struct {
		name         string
		crashAfter   string
		headerIsLate bool
	}{
		{"ロックを取った直後", "lock", true},
		{"要約を保存した直後", "save:generated", true},
		{"posting を保存した直後", "save:posting:0", true},
		{"見出しを投稿した直後", "post:1", false},
		{"見出しの ID を記録した直後", "save:posting:1", false},
		{"embed を1件投稿した直後", "post:2", false},
		{"最後の embed を投稿した直後", "post:3", false},
		{"全部投稿して posted にする前", "save:posting:3", false},
		{"posted を保存した直後", "save:posted", false},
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
			postsAtCrash := len(w.posts())

			w.now = w.now.Add(testLockTTL - time.Second)
			if _, err := w.newProcess().run(prodRequest); err != nil {
				t.Fatalf("Run within lock TTL error = %v", err)
			}
			if len(w.posts()) != postsAtCrash {
				t.Fatalf("posts = %q, want nothing posted while the lock is held", w.posts())
			}

			w.now = w.now.Add(time.Minute)
			for attempt := range 2 {
				if _, err := w.newProcess().run(prodRequest); err != nil {
					t.Fatalf("rerun %d error = %v", attempt+1, err)
				}
			}

			want := wantPosts
			if tt.headerIsLate {
				want = wantLatePosts
			}
			if !slices.Equal(w.posts(), want) {
				t.Errorf("posts = %q, want %q", w.posts(), want)
			}
			if w.summarizerCalls > 1 {
				t.Errorf("summarizer calls = %d, want at most 1", w.summarizerCalls)
			}
			if record := w.load(prodKey); record == nil || record.Status != state.StatusPosted || len(record.Messages) != len(wantPosts) {
				t.Errorf("record = %+v, want posted with %d messages", record, len(wantPosts))
			}
		})
	}
}

var (
	firstEmbed  = &discordgo.MessageEmbed{Title: "first", Description: "d1"}
	secondEmbed = &discordgo.MessageEmbed{Title: "second", Description: "d2"}
)

func (w *world) savePosting(messages ...state.Message) {
	w.t.Helper()
	record := state.Record{
		Status:           state.StatusPosting,
		Summary:          state.Summary{Content: wantPosts[0], Embeds: []*discordgo.MessageEmbed{firstEmbed, secondEmbed}},
		Messages:         messages,
		PostingStartedAt: w.now,
	}
	if _, err := w.openStore().Save(w.t.Context(), prodKey, record, 0); err != nil {
		w.t.Fatalf("Save error = %v", err)
	}
}

func (w *world) seed(authorID string, postedAt time.Time, content string, embed *discordgo.MessageEmbed) {
	message := &channelMessage{
		id:       fmt.Sprintf("message-%d", len(w.channel)+1),
		content:  content,
		embed:    embed,
		authorID: authorID,
		postedAt: postedAt,
	}
	w.channel = append(w.channel, message)
}

func TestRunReconcilesPostingWithChannelHistory(t *testing.T) {
	tests := []struct {
		name         string
		setup        func(w *world)
		wantNewPosts []string
		wantMessages int
		wantHeaderID string
	}{
		{
			name: "見出しだけ投稿済みなら embed だけ投稿する",
			setup: func(w *world) {
				w.savePosting()
				w.seed(testBotID, w.now, wantPosts[0], nil)
			},
			wantNewPosts: []string{"first", "second"},
			wantMessages: 3,
		},
		{
			name: "全部投稿済みなら何も投稿しない",
			setup: func(w *world) {
				w.savePosting()
				w.seed(testBotID, w.now, wantPosts[0], nil)
				w.seed(testBotID, w.now, "", firstEmbed)
				w.seed(testBotID, w.now, "", secondEmbed)
			},
			wantNewPosts: nil,
			wantMessages: 3,
		},
		{
			name:         "何も投稿されていなければ全部投稿する",
			setup:        func(w *world) { w.savePosting() },
			wantNewPosts: wantPosts,
			wantMessages: 3,
		},
		{
			name: "途中の embed だけ欠けていればそれだけ投稿する",
			setup: func(w *world) {
				w.savePosting()
				w.seed(testBotID, w.now, wantPosts[0], nil)
				w.seed(testBotID, w.now, "", secondEmbed)
			},
			wantNewPosts: []string{"first"},
			wantMessages: 3,
		},
		{
			name: "記録済みのメッセージが消されていても投稿し直さない",
			setup: func(w *world) {
				w.savePosting(state.Message{Kind: state.KindHeader, ID: "deleted-by-human"})
			},
			wantNewPosts: []string{"first", "second"},
			wantMessages: 3,
		},
		{
			name: "他の人の同じ内容や、投稿を始める前の Bot のメッセージは数えない",
			setup: func(w *world) {
				w.savePosting()
				w.seed("someone-else", w.now, wantPosts[0], nil)
				w.seed(testBotID, w.now.Add(-2*time.Hour), wantPosts[0], nil)
				w.seed(testBotID, w.now.Add(-2*time.Hour), "", firstEmbed)
			},
			wantNewPosts: wantPosts,
			wantMessages: 3,
		},
		{
			name: "投稿開始時刻の記録が無いときは、夕刊の締めより前の Bot のメッセージを数えない",
			setup: func(w *world) {
				record := state.Record{
					Status:  state.StatusPosting,
					Summary: state.Summary{Content: wantPosts[0], Embeds: []*discordgo.MessageEmbed{firstEmbed, secondEmbed}},
				}
				if _, err := w.openStore().Save(w.t.Context(), prodKey, record, 0); err != nil {
					w.t.Fatalf("Save error = %v", err)
				}
				w.seed(testBotID, testEdition.End.Add(-time.Minute), wantPosts[0], nil)
				w.seed(testBotID, testEdition.End.Add(time.Second), "", firstEmbed)
			},
			wantNewPosts: []string{wantPosts[0], "second"},
			wantMessages: 3,
		},
		{
			name: "同じ見出しが複数あれば、投稿開始に近い古い方を記録する",
			setup: func(w *world) {
				w.savePosting()
				w.seed(testBotID, w.now, wantPosts[0], nil)
				w.seed(testBotID, w.now.Add(time.Minute), wantPosts[0], nil)
				w.seed(testBotID, w.now, "", firstEmbed)
				w.seed(testBotID, w.now, "", secondEmbed)
			},
			wantNewPosts: nil,
			wantMessages: 3,
			wantHeaderID: "message-1",
		},
		{
			name: "同じ内容の embed が2件あっても1件ずつ対応づける",
			setup: func(w *world) {
				record := state.Record{
					Status:           state.StatusPosting,
					Summary:          state.Summary{Embeds: []*discordgo.MessageEmbed{firstEmbed, firstEmbed}},
					PostingStartedAt: w.now,
				}
				if _, err := w.openStore().Save(w.t.Context(), prodKey, record, 0); err != nil {
					w.t.Fatalf("Save error = %v", err)
				}
				w.seed(testBotID, w.now, "", firstEmbed)
			},
			wantNewPosts: []string{"first"},
			wantMessages: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			tt.setup(w)
			before := len(w.posts())

			p := w.newProcess()
			if _, err := p.run(prodRequest); err != nil {
				t.Fatalf("Run error = %v", err)
			}

			if got := w.posts()[before:]; !slices.Equal(got, tt.wantNewPosts) {
				t.Errorf("new posts = %q, want %q", got, tt.wantNewPosts)
			}
			record := w.load(prodKey)
			if record == nil || record.Status != state.StatusPosted || len(record.Messages) != tt.wantMessages {
				t.Fatalf("record = %+v, want posted with %d messages", record, tt.wantMessages)
			}
			if tt.wantHeaderID != "" && record.Messages[0].ID != tt.wantHeaderID {
				t.Errorf("header id = %s, want %s", record.Messages[0].ID, tt.wantHeaderID)
			}
			ids := make(map[string]bool)
			for _, message := range record.Messages {
				if ids[message.ID] {
					t.Errorf("message id %s is recorded twice: %+v", message.ID, record.Messages)
				}
				ids[message.ID] = true
			}
			if w.collectorCalls != 0 || w.summarizerCalls != 0 {
				t.Errorf("collector = %d, summarizer = %d, want 0 and 0", w.collectorCalls, w.summarizerCalls)
			}
			if len(p.notifier.errors) != 0 {
				t.Errorf("unexpected error notifications: %v", p.notifier.errors)
			}
		})
	}
}

func TestRunDoesNotPostWhenHistoryFails(t *testing.T) {
	w := newWorld(t)
	w.savePosting()
	w.historyErr = errBoom

	p := w.newProcess()
	if _, err := p.run(prodRequest); !errors.Is(err, errBoom) {
		t.Fatalf("Run error = %v, want errBoom", err)
	}
	if len(w.posts()) != 0 {
		t.Errorf("posts = %q, want nothing posted", w.posts())
	}
	if len(p.notifier.errors) == 0 {
		t.Error("operators should be notified")
	}
	if record := w.load(prodKey); record == nil || record.Status != state.StatusPosting {
		t.Errorf("record = %+v, want posting", record)
	}
}

func TestRunResendOfMessageMissingFromHistoryIsDeduplicatedByNonce(t *testing.T) {
	w := newWorld(t)

	crashing := w.newProcess()
	crashing.crashAfter = "post:1"
	_, _ = crashing.run(prodRequest)
	if !crashing.dead {
		t.Fatal("the run never posted the header")
	}
	w.channel[0].inFlight = true

	w.now = w.now.Add(testLockTTL + time.Minute)
	if _, err := w.newProcess().run(prodRequest); err != nil {
		t.Fatalf("rerun error = %v", err)
	}
	if !slices.Equal(w.posts(), wantPosts) {
		t.Errorf("posts = %q, want %q", w.posts(), wantPosts)
	}
	if record := w.load(prodKey); record == nil || record.Messages[0].ID != w.channel[0].id {
		t.Errorf("record = %+v, want the header recorded with the original message id", record)
	}
}

func TestMessageNonce(t *testing.T) {
	header := outgoingMessage{kind: state.KindHeader}
	embed := outgoingMessage{kind: state.KindEmbed, index: 1}

	nonces := map[string]bool{
		header.nonce("prod/2026-12-12"):          true,
		embed.nonce("prod/2026-12-12"):           true,
		header.nonce("prod/2026-12-13"):          true,
		header.nonce("dev/2026-12-12/execution"): true,
	}
	if len(nonces) != 4 {
		t.Errorf("nonces should differ per key and message: %v", nonces)
	}
	for nonce := range nonces {
		if len(nonce) != 25 {
			t.Errorf("nonce %q has %d characters, want 25", nonce, len(nonce))
		}
	}
	again := outgoingMessage{kind: state.KindHeader}
	if !nonces[again.nonce("prod/2026-12-12")] {
		t.Error("nonce should be stable for the same key and message")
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
			if len(w.posts()) != 0 {
				t.Errorf("posts = %q, want nothing posted", w.posts())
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

func jstTime(hour, minute int) time.Time {
	return time.Date(2026, 12, 12, hour, minute, 0, 0, jst)
}

func count(messages []string, substring string) int {
	n := 0
	for _, message := range messages {
		if strings.Contains(message, substring) {
			n++
		}
	}
	return n
}

func TestRunMarksLateDelivery(t *testing.T) {
	tests := []struct {
		name          string
		now           time.Time
		request       Request
		wantPosts     []string
		wantDelayed   int
		wantRecovered int
	}{
		{"19:00 は通常どおり", jstTime(19, 0), prodRequest, wantPosts, 0, 0},
		{"19:09 は通常どおり", jstTime(19, 9), prodRequest, wantPosts, 0, 0},
		{"19:10 からは遅れた旨を添え、遅延と回復を通知する", jstTime(19, 10), prodRequest, wantLatePosts, 1, 1},
		{"22:55 も同じ", jstTime(22, 55), prodRequest, wantLatePosts, 1, 1},
		{"23:00 を過ぎても、投稿できれば断念にはしない", jstTime(23, 0), prodRequest, wantLatePosts, 1, 1},
		{"実行ごとに状態を分けるターゲットは、遅れを判定しない", jstTime(22, 0), Request{Edition: testEdition, TargetName: "dev", GuildID: "g", ChannelID: "ch1", BotID: testBotID, RunID: "exec-1"}, wantPosts, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := newWorld(t)
			w.now = tt.now

			p := w.newProcess()
			if _, err := p.run(tt.request); err != nil {
				t.Fatalf("Run error = %v", err)
			}
			if !slices.Equal(w.posts(), tt.wantPosts) {
				t.Errorf("posts = %q, want %q", w.posts(), tt.wantPosts)
			}
			if got := count(p.notifier.errors, "配信が遅れています"); got != tt.wantDelayed {
				t.Errorf("delay notices = %d, want %d: %v", got, tt.wantDelayed, p.notifier.errors)
			}
			if got := count(p.notifier.infos, "遅れて配信しました"); got != tt.wantRecovered {
				t.Errorf("recovery notices = %d, want %d: %v", got, tt.wantRecovered, p.notifier.infos)
			}
			if got := count(p.notifier.errors, "配信できませんでした"); got != 0 {
				t.Errorf("abandon notices = %d, want 0", got)
			}
		})
	}
}

func TestRunNotifiesDelayRecoveryAndAbandonOnce(t *testing.T) {
	w := newWorld(t)
	w.summarize = func() (string, error) { return "", errBoom }

	var errorNotices, infoNotices []string
	runAt := func(hour, minute int) error {
		t.Helper()
		w.now = jstTime(hour, minute)
		p := w.newProcess()
		_, err := p.run(prodRequest)
		errorNotices = append(errorNotices, p.notifier.errors...)
		infoNotices = append(infoNotices, p.notifier.infos...)
		return err
	}

	for _, at := range [][2]int{{19, 0}, {19, 5}} {
		if err := runAt(at[0], at[1]); !errors.Is(err, errNoHighlights) {
			t.Fatalf("Run at %v error = %v, want errNoHighlights", at, err)
		}
	}
	if got := count(errorNotices, "配信が遅れています"); got != 0 {
		t.Fatalf("delay notices before 19:10 = %d, want 0", got)
	}

	for _, at := range [][2]int{{19, 10}, {19, 15}, {22, 55}} {
		if err := runAt(at[0], at[1]); !errors.Is(err, errNoHighlights) {
			t.Fatalf("Run at %v error = %v, want errNoHighlights", at, err)
		}
	}
	if got := count(errorNotices, "配信が遅れています"); got != 1 {
		t.Errorf("delay notices = %d, want 1", got)
	}
	if got := count(errorNotices, "配信できませんでした"); got != 0 {
		t.Errorf("abandon notices before 23:00 = %d, want 0", got)
	}

	for _, at := range [][2]int{{23, 0}, {23, 5}} {
		if err := runAt(at[0], at[1]); !errors.Is(err, errNoHighlights) {
			t.Fatalf("Run at %v error = %v, want errNoHighlights", at, err)
		}
	}
	if got := count(errorNotices, "配信できませんでした"); got != 1 {
		t.Errorf("abandon notices = %d, want 1", got)
	}
	if got := count(errorNotices, "配信が遅れています"); got != 1 {
		t.Errorf("delay notices = %d, want 1", got)
	}

	w.summarize = twoHighlights
	if err := runAt(23, 30); err != nil {
		t.Fatalf("recovery Run error = %v", err)
	}
	if !slices.Equal(w.posts(), wantLatePosts) {
		t.Errorf("posts = %q, want %q", w.posts(), wantLatePosts)
	}
	if got := count(infoNotices, "遅れて配信しました"); got != 1 {
		t.Errorf("recovery notices = %d, want 1", got)
	}
}

func TestRunReportsAbandonWhenStoreIsDownAfterDeadline(t *testing.T) {
	w := newWorld(t)
	w.now = jstTime(23, 0)

	p := w.newProcess()
	p.store = &failingStore{failAt: "load", inner: p.store}
	if _, err := p.run(prodRequest); !errors.Is(err, errBoom) {
		t.Fatalf("Run error = %v, want errBoom", err)
	}
	if got := count(p.notifier.errors, "配信できませんでした"); got != 1 {
		t.Errorf("abandon notices = %d, want 1: %v", got, p.notifier.errors)
	}
}

func TestRunLateNoteIsNotAddedTwice(t *testing.T) {
	w := newWorld(t)
	w.now = jstTime(19, 30)

	failing := w.newProcess()
	failing.failPostAt = 1
	if _, err := failing.run(prodRequest); !errors.Is(err, errBoom) {
		t.Fatalf("Run error = %v, want errBoom", err)
	}

	w.now = jstTime(19, 35)
	if _, err := w.newProcess().run(prodRequest); err != nil {
		t.Fatalf("rerun error = %v", err)
	}
	if !slices.Equal(w.posts(), wantLatePosts) {
		t.Errorf("posts = %q, want %q", w.posts(), wantLatePosts)
	}
}
