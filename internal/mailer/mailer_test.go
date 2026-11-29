package mailer

import (
	"bufio"
	"fmt"
	"net"
	"net/smtp"
	"strings"
	"testing"
	"time"
)

func TestNilMailerSendsNothing(t *testing.T) {
	var m *Mailer = New(Config{})
	if m.Enabled() {
		t.Fatal("mailer without host should be disabled")
	}
	if err := m.Send(Message{To: "a@b.c"}); err == nil {
		t.Fatal("nil mailer sent")
	}
}

func TestSendBuildsAMessage(t *testing.T) {
	m := New(Config{Host: "smtp.example.org", Username: "bot@example.org", Password: "x", From: "BomClaw <bot@example.org>"})
	var got []byte
	var gotFrom string
	m.send = func(addr string, a smtp.Auth, from string, to []string, msg []byte) error {
		if addr != "smtp.example.org:587" || a == nil || to[0] != "an@acme.vn" {
			t.Errorf("addr=%s to=%v", addr, to)
		}
		got, gotFrom = msg, from
		return nil
	}
	if err := m.Send(Message{To: "an@acme.vn", Subject: "Lời mời vào Acme", Body: "line1\nline2"}); err != nil {
		t.Fatal(err)
	}
	s := string(got)
	if gotFrom != "bot@example.org" || !strings.Contains(s, "To: an@acme.vn\r\n") || !strings.Contains(s, "line1\r\nline2") ||
		!strings.Contains(s, "Subject: =?utf-8?q?") {
		t.Errorf("message:\n%s", s)
	}
	if err := m.Send(Message{To: "x@y.z\r\nBcc: evil@z", Subject: "s"}); err == nil {
		t.Error("header injection accepted")
	}
}

// TestSendOverTheWire talks real SMTP to a minimal local server.
func TestSendOverTheWire(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		r := bufio.NewReader(c)
		say := func(s string) { fmt.Fprintf(c, "%s\r\n", s) }
		say("220 test ESMTP")
		var data strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			if inData {
				if line == ".\r\n" {
					inData = false
					say("250 queued")
					got <- data.String()
					continue
				}
				data.WriteString(line)
				continue
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(cmd, "EHLO"):
				say("250-test\r\n250 AUTH PLAIN")
			case strings.HasPrefix(cmd, "AUTH"):
				say("235 ok")
			case strings.HasPrefix(cmd, "DATA"):
				inData = true
				say("354 go")
			case strings.HasPrefix(cmd, "QUIT"):
				say("221 bye")
				return
			default:
				say("250 ok")
			}
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	m := New(Config{Host: "127.0.0.1", Port: port, Username: "bot", Password: "pw", From: "BomClaw <bot@localhost>"})
	if err := m.Send(Message{To: "an@acme.vn", Subject: "Hi", Body: "link: https://x/reset/abc"}); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-got:
		if !strings.Contains(d, "https://x/reset/abc") || !strings.Contains(d, "To: an@acme.vn") {
			t.Errorf("data = %s", d)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("server got nothing")
	}
}
