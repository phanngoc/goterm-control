package redact

import (
	"bytes"
	"strings"
	"testing"
)

func TestText(t *testing.T) {
	tg := "1234567890:" + strings.Repeat("Ab_9", 9)
	for _, c := range []struct{ in, secret, keeps string }{
		{`Post "https://api.telegram.org/bot` + tg + `/getUpdates": read tcp: reset`, tg, "/getUpdates"},
		{"token is " + tg, tg, "token is"},
		{"Authorization: Bearer abcdefghijklmnop1234", "abcdefghijklmnop1234", "Authorization"},
		{"GET /x?api_key=abcdef123456&page=2", "abcdef123456", "&page=2"},
		{`{"password":"hunter2hunter2","user":"an"}`, "hunter2hunter2", `"user":"an"`},
		{"dial postgres://app:s3cretpw@db:5432/x", "s3cretpw", "@db:5432/x"},
		{"key sk-ant-REDACTED used", "abcdefghijklmnopqrst", "used"},
		{"CLOUDFLARE_API_TOKEN=abcDEF123456789", "abcDEF123456789", "CLOUDFLARE_API_TOKEN="},
	} {
		got := Text(c.in)
		if strings.Contains(got, c.secret) || !strings.Contains(got, c.keeps) {
			t.Errorf("Text(%q) = %q", c.in, got)
		}
	}
	for _, plain := range []string{
		"2026/12/31 13:03:27 scheduler: pr-review-watch ok in 807ms",
		"claude: session_id=3f1a58d2-8c73-426c-bce4-b0233293a058",
		"input tokens: 59191, output tokens: 12",
	} {
		if got := Text(plain); got != plain {
			t.Errorf("Text changed a plain line: %q -> %q", plain, got)
		}
	}
}

func TestWriterReportsTheWholeWrite(t *testing.T) {
	var b bytes.Buffer
	in := []byte("password=abcdefgh\n")
	if n, err := Writer(&b).Write(in); n != len(in) || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if strings.Contains(b.String(), "abcdefgh") {
		t.Fatal(b.String())
	}
}
