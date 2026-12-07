package redact

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestTextKinds(t *testing.T) {
	cases := []struct {
		name, in, want string
		n              int
	}{
		{"openai", "use sk-abc123DEF456ghi789JKL012mno for the demo", "use [REDACTED:openai_key] for the demo", 1},
		{"openai project", "key sk-proj-Ab12Cd34Ef56Gh78Ij90Kl12Mn34 ok", "key [REDACTED:openai_key] ok", 1},
		{"anthropic", "sk-ant-api03-AbCdEf0123456789xyzXYZ_-abc is mine", "[REDACTED:anthropic_key] is mine", 1},
		{"aws access key", "the id AKIAIOSFODNN7EXAMPLE works", "the id [REDACTED:aws_access_key] works", 1},
		{"aws session key", "ASIAY34FZKBOKMUTVV7A expired", "[REDACTED:aws_access_key] expired", 1},
		{"aws secret", "aws secret wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY please rotate", "aws secret [REDACTED:aws_secret_key] please rotate", 1},
		{"aws secret assignment", "aws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "aws_secret_access_key = [REDACTED:aws_secret_key]", 1},
		{"github classic", "token ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789", "token [REDACTED:github_token]", 1},
		{"github oauth", "gho_16C7e42F292c6912E7710c838347Ae178B4a here", "[REDACTED:github_token] here", 1},
		{"github fine grained", "github_pat_11ABCDEFG0123456789_abcdefghijklmnopqrstuvwxyz", "[REDACTED:github_token]", 1},
		{"slack", "xoxb-1234567890-0987654321-AbCdEfGhIjKl", "[REDACTED:slack_token]", 1},
		{"slack user", "use xoxp-11111-22222-33333-abcdef please", "use [REDACTED:slack_token] please", 1},
		{"google api key", "AIzaSyD-1234567890abcdefghijklmnopqrstu is the maps key", "[REDACTED:google_api_key] is the maps key", 1},
		{"stripe live", "sk_live_51HabcDEF123ghiJKL456", "[REDACTED:stripe_key]", 1},
		{"stripe restricted", "rk_live_51Habc123DEFghi", "[REDACTED:stripe_key]", 1},
		{"stripe test", "test with sk_test_4eC39HqLyjWDarjtT1zdp7dc", "test with [REDACTED:stripe_key]", 1},
		{"jwt", "here eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U done", "here [REDACTED:jwt] done", 1},
		{"pem", "-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\nabc\n-----END RSA PRIVATE KEY-----\nthanks", "[REDACTED:private_key]\nthanks", 1},
		{"pem openssh", "x -----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAA\n-----END OPENSSH PRIVATE KEY----- y", "x [REDACTED:private_key] y", 1},
		{"bearer", "send Authorization: Bearer abc123def456ghi789", "send Authorization: Bearer [REDACTED:bearer_token]", 1},
		{"url password", "connect to postgres://admin:hunter2@db.example.com:5432/app", "connect to postgres://admin:[REDACTED:url_password]@db.example.com:5432/app", 1},
		{"spoken password", "the password is hunter2 okay", "the password is [REDACTED:password] okay", 1},
		{"spoken password word", "My password is swordfish.", "My password is [REDACTED:password].", 1},
		{"spoken api key", "the API key is abc123xyz", "the API key is [REDACTED:api_key]", 1},
		{"spoken token colon", "token: Zx9vQ2", "token: [REDACTED:token]", 1},
		{"spoken passcode", "The meeting passcode is 849201.", "The meeting passcode is [REDACTED:password].", 1},
		{"spoken equals", "password=Tr0ub4dor&3 then", "password=[REDACTED:password] then", 1},
		{"high entropy", "value Q2hhbmdlTWUxMjM0NTY3ODkwQWJjRGVmR2hpSmts end", "value [REDACTED:high_entropy] end", 1},
		{"two secrets", "AKIAIOSFODNN7EXAMPLE and ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789", "[REDACTED:aws_access_key] and [REDACTED:github_token]", 2},
		{"spoken key after redaction", "the api key is sk-abc123DEF456ghi789JKL012mno", "the api key is [REDACTED:openai_key]", 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, n := Text(c.in)
			if got != c.want || n != c.n {
				t.Errorf("Text(%q)\n got  %q (%d)\n want %q (%d)", c.in, got, n, c.want, c.n)
			}
		})
	}
}

func TestTextNoFalsePositives(t *testing.T) {
	cases := []string{
		"We'll charge $1,500 per seat, not $15,000.",
		"Let's meet on 2026-11-04 at 10:30 and review Q3 numbers.",
		"The password is required for every account.",
		"The password is incorrect, try again.",
		"The api key is in the vault.",
		"Your token is expired, so refresh it.",
		"The secret is out now.",
		"The pin is on the map.",
		"We use bearer authentication for the API.",
		"She was the bearer of bad news.",
		"Join at https://meet.google.com/abc-defg-hij please.",
		"Zoom meeting ID 812 3456 7890.",
		"https://teams.microsoft.com/l/meetup-join/19%3ameeting_NjA2ZTM4YjEtZDk4Ni00YmQ5LWI0MzctZTk5NzJiNjRmZjQ5%40thread.v2/0",
		"The commit is 3f786850e387550fdab836ed7e6dc881de23001b.",
		"Our risk-assessment-framework-for-the-team is ready.",
		"Call ID 550e8400-e29b-41d4-a716-446655440000 failed.",
		"I think the sk- prefix is for OpenAI keys.",
		"Revenue grew 12% to 4.5 million in 2026.",
		"No, not Q1. Q2.",
		"日本語のテキストはそのままです。",
		"La contraseña es importante para todos.",
	}
	for _, in := range cases {
		if got, n := Text(in); n != 0 || got != in {
			t.Errorf("Text(%q) = %q (%d), want unchanged", in, got, n)
		}
	}
}

func TestJSON(t *testing.T) {
	in := []byte(`{
  "title": "Pricing",
  "count": 3,
  "price": 1500.50,
  "utterances": [
    {"speaker": "Ana", "text": "the password is hunter2"},
    {"speaker": "Ben", "text": "fine", "meta": {"key": "AKIAIOSFODNN7EXAMPLE", "ok": true, "n": null}}
  ],
  "ghp_aBcDeFgHiJkLmNoPqRsTuVwXyZ0123456789": "key-as-name",
  "z": "<b>&</b>"
}`)
	out, n := JSON(in)
	if n != 3 {
		t.Fatalf("count = %d, want 3\n%s", n, out)
	}
	if !json.Valid(out) {
		t.Fatalf("output is not valid JSON:\n%s", out)
	}
	s := string(out)
	for _, want := range []string{
		`"text": "the password is [REDACTED:password]"`,
		`"key": "[REDACTED:aws_access_key]"`,
		`"[REDACTED:github_token]": "key-as-name"`,
		`"price": 1500.50`,
		`"z": "<b>&</b>"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("output lacks %s:\n%s", want, s)
		}
	}
	// Key order and layout stay as they were.
	order := []string{`"title"`, `"count"`, `"price"`, `"utterances"`, `"[REDACTED:github_token]"`, `"z"`}
	last := -1
	for _, k := range order {
		i := strings.Index(s, k)
		if i < last {
			t.Errorf("key %s moved", k)
		}
		last = i
	}
	if strings.Count(s, "\n") != strings.Count(string(in), "\n") {
		t.Errorf("layout changed:\n%s", s)
	}
}

func TestJSONEscapedSecret(t *testing.T) {
	in := []byte(`["line one\n-----BEGIN PRIVATE KEY-----\nMIIabc\n-----END PRIVATE KEY-----", "token \u003d Zx9vQ2"]`)
	out, n := JSON(in)
	if n != 2 {
		t.Fatalf("count = %d, want 2: %s", n, out)
	}
	var got []string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got[0] != "line one\n[REDACTED:private_key]" || got[1] != "token = [REDACTED:token]" {
		t.Errorf("got %q", got)
	}
}

func TestJSONUnchanged(t *testing.T) {
	in := []byte(`{"a": "plain text", "b": [1, 2, "three"]}`)
	out, n := JSON(in)
	if n != 0 || string(out) != string(in) {
		t.Errorf("JSON changed clean input: %s (%d)", out, n)
	}
}

func TestJSONFallsBackToText(t *testing.T) {
	in := []byte("not json: the password is hunter2 {")
	out, n := JSON(in)
	if n != 1 || string(out) != "not json: the password is [REDACTED:password] {" {
		t.Errorf("got %q (%d)", out, n)
	}
}

func FuzzJSON(f *testing.F) {
	f.Add([]byte(`{"a":"the password is hunter2","b":["AKIAIOSFODNN7EXAMPLE",1,null]}`))
	f.Add([]byte(`"sk-abc123DEF456ghi789JKL012mno"`))
	f.Add([]byte(`not json`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		out, n := JSON(raw)
		if json.Valid(raw) && !json.Valid(out) {
			t.Fatalf("JSON(%q) = %q is not valid JSON", raw, out)
		}
		if n == 0 && string(out) != string(raw) {
			t.Fatalf("JSON(%q) changed input with count 0", raw)
		}
	})
}
