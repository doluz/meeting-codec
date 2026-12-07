package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/doluz/meeting-codec/codec"
	"github.com/doluz/meeting-codec/connectors/meetstream"
)

func streamCmd(g *globals) *cobra.Command {
	var (
		from, bot, listen, title, sourceID string
		flush                              time.Duration
	)
	cmd := &cobra.Command{
		Use:   "stream [events.jsonl]",
		Short: "Encode a call while it is happening",
		Long: `Encode a live call as it happens, so "what did we just agree?" works mid-call.
A line is seekable about a second after it arrives.

Inputs:
  --from stdin       JSON lines: codec live events, MeetStream webhook bodies, or
                     the lines "meetstream listen --json" prints
  --from file        replay a recorded JSONL stream in one go (same files as live)
  --from meetstream  receive MeetStream live-transcript webhooks on --listen
                     (127.0.0.1 only; point the bot's live_transcription_required
                     webhook at it through your own tunnel)

Codec live event shape (one JSON object per line):
  {"type":"start","source":"zoom","source_id":"call-42","title":"Standup","started_at":"2026-12-07T15:00:00Z"}
  {"type":"utterance","id":"u1","speaker":"Ana","start_ms":5000,"end_ms":9000,"text":"...","partial":false}
  {"type":"end"}`,
		Example: `  meetstream listen --json | mcodec stream --from stdin --bot <bot-id>
  mcodec stream --from meetstream --listen 127.0.0.1:8787 --bot <bot-id>
  mcodec stream --from file recorded.jsonl`,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := g.open()
			if err != nil {
				return err
			}
			r := &streamRunner{g: g, c: c, bot: bot, title: title, sourceID: sourceID, streams: map[string]*liveCall{}}
			ctx := cmd.Context()
			switch from {
			case "file":
				if len(args) != 1 {
					return exitWith(ExitUsage, fmt.Errorf("--from file needs one JSONL path"))
				}
				f, err := os.Open(args[0])
				if err != nil {
					return err
				}
				defer f.Close()
				if err := r.readLines(ctx, f, false); err != nil {
					return err
				}
				return r.finish(ctx)
			case "", "stdin":
				go r.ticker(ctx, flush)
				if err := r.readLines(ctx, os.Stdin, true); err != nil {
					return err
				}
				return r.finish(ctx)
			case "meetstream":
				return r.serveHTTP(ctx, listen, flush)
			default:
				return exitWith(ExitUsage, fmt.Errorf("--from %q: use stdin, file or meetstream", from))
			}
		},
	}
	f := cmd.Flags()
	f.StringVar(&from, "from", "stdin", "stdin, file or meetstream")
	f.StringVar(&bot, "bot", "", "only this MeetStream bot id; the stream ends when the bot stops")
	f.StringVar(&listen, "listen", "127.0.0.1:8787", "address for --from meetstream (loopback only)")
	f.StringVar(&title, "title", "", "meeting title for the live call")
	f.StringVar(&sourceID, "source-id", "", "source id when the events carry none")
	f.DurationVar(&flush, "flush", time.Second, "how often new lines become seekable")
	return cmd
}

type liveCall struct {
	st      *codec.Stream
	start   time.Time
	dirty   bool
	ended   bool
	meeting string
}

type streamRunner struct {
	g        *globals
	c        *codec.Codec
	bot      string
	title    string
	sourceID string
	mu       sync.Mutex
	streams  map[string]*liveCall // source:source_id
	current  string               // for codec events: the open call
	done     chan struct{}
}

func (r *streamRunner) call(ctx context.Context, start codec.LiveEvent) (*liveCall, error) {
	key := start.Source + ":" + start.SourceID
	if lc := r.streams[key]; lc != nil {
		return lc, nil
	}
	if start.Title == "" {
		start.Title = firstNonEmpty(r.title, "Live call")
	}
	st, err := r.c.OpenStream(ctx, start)
	if err != nil {
		return nil, err
	}
	lc := &liveCall{st: st, start: start.StartedAt}
	r.streams[key] = lc
	r.g.say("streaming %s", key)
	return lc, nil
}

// handle applies one input line or body.
func (r *streamRunner) handle(ctx context.Context, data []byte) error {
	data = []byte(strings.TrimSpace(string(data)))
	if len(data) == 0 {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var probe struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(data, &probe) == nil && (probe.Type == "start" || probe.Type == "utterance" || probe.Type == "end") {
		var ev codec.LiveEvent
		if err := json.Unmarshal(data, &ev); err != nil {
			return err
		}
		switch ev.Type {
		case "start":
			if ev.SourceID == "" {
				ev.SourceID = r.sourceID
			}
			if ev.StartedAt.IsZero() {
				ev.StartedAt = time.Now().UTC().Truncate(time.Second)
			}
			lc, err := r.call(ctx, ev)
			if err != nil {
				return err
			}
			_ = lc
			r.current = ev.Source + ":" + ev.SourceID
		case "utterance":
			lc := r.streams[r.current]
			if lc == nil {
				return fmt.Errorf("utterance before a start event")
			}
			lc.dirty = true
			return lc.st.Add(ev)
		case "end":
			if lc := r.streams[r.current]; lc != nil && !lc.ended {
				lc.ended = true
				return lc.st.End(ctx)
			}
		}
		return nil
	}
	// MeetStream webhook body or a "meetstream listen --json" line.
	ev, err := meetstream.ParseListenLine(data)
	if errors.Is(err, meetstream.ErrNotEvent) {
		return nil
	}
	if err != nil {
		if ev, err = meetstream.ParseWebhook(data); err != nil {
			r.g.say("skipped a line that is not an event: %v", err)
			return nil
		}
	}
	if ev.BotID == "" || r.bot != "" && ev.BotID != r.bot {
		return nil
	}
	when := ev.Time
	if when.IsZero() {
		when = time.Now()
	}
	lc, err := r.call(ctx, codec.LiveEvent{Source: "meetstream", SourceID: ev.BotID, StartedAt: when.UTC().Truncate(time.Second)})
	if err != nil {
		return err
	}
	switch ev.Kind {
	case meetstream.KindTranscript:
		var evs []codec.LiveEvent
		for _, u := range ev.Utterances {
			le := codec.LiveEvent{ID: u.ID, Speaker: u.Speaker, StartMS: u.StartMS, EndMS: u.EndMS, Text: u.Text, Partial: !u.Final}
			if !u.Timed {
				le.StartMS = max(0, when.Sub(lc.start).Milliseconds())
				le.EndMS = le.StartMS + int64(len(strings.Fields(u.Text)))*400
			}
			evs = append(evs, le)
		}
		lc.dirty = true
		return lc.st.Add(evs...)
	case meetstream.KindStatus:
		if (ev.Status == "Stopped" || ev.Status == "Done" || ev.Status == "Leaving") && !lc.ended {
			lc.ended = true
			if err := lc.st.End(ctx); err != nil {
				return err
			}
			r.g.say("call %s ended; meeting %s", ev.BotID, lc.st.Meeting())
			if r.bot != "" && r.done != nil {
				close(r.done)
				r.done = nil
			}
		}
	}
	return nil
}

func (r *streamRunner) flushAll(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, lc := range r.streams {
		if !lc.dirty || lc.ended {
			continue
		}
		if err := lc.st.Flush(ctx); err != nil {
			r.g.say("%s: flush failed: %v", key, err)
			continue
		}
		lc.dirty = false
		if lc.meeting == "" && lc.st.Meeting() != "" {
			lc.meeting = lc.st.Meeting()
			r.g.say("%s is meeting %s", key, lc.meeting)
		}
	}
}

func (r *streamRunner) ticker(ctx context.Context, every time.Duration) {
	if every <= 0 {
		every = time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			r.flushAll(ctx)
		}
	}
}

func (r *streamRunner) readLines(ctx context.Context, in io.Reader, live bool) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 1<<16), 1<<24)
	for sc.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		if err := r.handle(ctx, sc.Bytes()); err != nil {
			return err
		}
	}
	return sc.Err()
}

// finish ends calls that never got an end event only when the input ended
// cleanly; their final state is flushed.
func (r *streamRunner) finish(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key, lc := range r.streams {
		if lc.ended {
			continue
		}
		if err := lc.st.Flush(ctx); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		r.g.say("%s: input ended without an end event; the call stays live (resume by streaming more, or send {\"type\":\"end\"})", key)
	}
	if r.g.json {
		var out []map[string]string
		for key, lc := range r.streams {
			out = append(out, map[string]string{"source": key, "meeting": lc.st.Meeting()})
		}
		return r.g.printJSON(map[string]any{"streams": out})
	}
	return nil
}

func (r *streamRunner) serveHTTP(ctx context.Context, addr string, flush time.Duration) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return exitWith(ExitUsage, err)
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return exitWith(ExitUsage, fmt.Errorf("--listen %s: only loopback addresses are allowed; expose it with your own tunnel", addr))
	}
	r.done = make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			http.Error(w, "POST only", http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(io.LimitReader(req.Body, 4<<20))
		if err != nil {
			http.Error(w, "bad body", http.StatusBadRequest)
			return
		}
		if err := r.handle(req.Context(), body); err != nil {
			r.g.say("event failed: %v", err)
			http.Error(w, "failed", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	srv := &http.Server{Addr: addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	r.g.say("listening on http://%s/ for MeetStream live-transcript webhooks (Ctrl-C to stop)", addr)
	go r.ticker(ctx, flush)
	go func() { _ = srv.Serve(ln) }()
	done := r.done
	select {
	case <-ctx.Done():
	case <-done:
	}
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shut)
	r.flushAll(context.Background())
	return r.finish(context.Background())
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
