package fireflies

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/doluz/meeting-codec/connectors/internal/core"
)

// Fireflies can report errors inside a 200 GraphQL response.
func TestGraphQLErrors(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, body)
	}))
	defer srv.Close()
	c, err := New(core.Config{APIKey: "k", BaseURL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	body = `{"data":null,"errors":[{"message":"Invalid API key","code":"auth_failed","extensions":{"code":"auth_failed","status":401}}]}`
	if _, err := c.List(context.Background(), time.Time{}); !errors.Is(err, core.ErrAuth) {
		t.Errorf("auth_failed: %v, want ErrAuth", err)
	}
	body = `{"data":{"transcript":null},"errors":[{"message":"Transcript not found","code":"object_not_found","extensions":{"code":"object_not_found","status":404}}]}`
	_, err = c.Fetch(context.Background(), core.Ref{SourceID: "x"})
	if err == nil || errors.Is(err, core.ErrAuth) || !strings.Contains(err.Error(), "object_not_found") {
		t.Errorf("object_not_found: %v", err)
	}
}

func TestRawTextOption(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":{"transcript":{"id":"a","title":"T","date":1764774000000,"is_live":false,
		  "sentences":[{"index":0,"speaker_name":"","speaker_id":3,"raw_text":"um hello","text":"Hello.","start_time":"1.5","end_time":null}]}}}`)
	}))
	defer srv.Close()
	c, _ := New(core.Config{APIKey: "k", BaseURL: srv.URL, Extra: map[string]string{"text_field": "raw_text"}})
	tr, err := c.Fetch(context.Background(), core.Ref{SourceID: "a"})
	if err != nil {
		t.Fatal(err)
	}
	u := tr.Utterances[0]
	if u.Text != "um hello" || u.Speaker != "Speaker 3" || u.StartMS != 1500 || u.EndMS != 1500 {
		t.Errorf("utterance %+v", u)
	}
}
