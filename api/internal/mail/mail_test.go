package mail

import (
	"bufio"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	netmail "net/mail"
	"strings"
	"testing"
	"time"
)

// server is an SMTP server on this machine for one connection. end answers the
// message; "" hangs up instead.
func server(t *testing.T, end string) (*Sender, <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	got := make(chan string, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		say := func(s string) { _, _ = io.WriteString(c, s+"\r\n") }
		say("220 test")
		in, data, msg := bufio.NewScanner(c), false, ""
		for in.Scan() {
			switch line := in.Text(); {
			case data && line == ".":
				if data = false; end == "" {
					return
				}
				got <- msg
				say(end)
			case data:
				msg += line + "\r\n"
			case line == "DATA":
				data = true
				say("354 go")
			case line == "QUIT":
				return // without an answer: the message was accepted all the same
			default:
				say("250 ok")
			}
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	return New(Config{Host: "127.0.0.1", Port: port, From: "Arib POS <no-reply@arib.test>"}, slog.New(slog.DiscardHandler)), got
}

func warnBy(s *Sender, days int) error {
	stopped := time.Date(2027, 1, 5, 23, 0, 0, 0, time.UTC) // 6 January in Cairo
	return s.SendCloudDataWarning(context.Background(), "owner@shop.test", "متجر", stopped, stopped.AddDate(0, 0, 30), days)
}

func TestCloudDataWarning_ArabicEmail(t *testing.T) {
	s, got := server(t, "250 queued")
	if err := warnBy(s, 7); err != nil {
		t.Fatal(err)
	}
	m, err := netmail.ReadMessage(strings.NewReader(<-got))
	if err != nil {
		t.Fatal(err)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(m.Header.Get("Subject"))
	if err != nil || !strings.Contains(subject, "7 أيام") {
		t.Errorf("subject %q, %v", subject, err)
	}
	body, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, m.Body))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"«متجر»", "6 يناير 2027", "5 فبراير 2027", "7 أيام", "على أجهزتك لا تتأثر"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("no %q in\n%s", want, body)
		}
	}
}

func TestCloudDataWarning_SaysWhetherItWasSent(t *testing.T) {
	refused, _ := server(t, "550 no")
	if err := warnBy(refused, 1); err == nil || errors.Is(err, ErrUncertain) {
		t.Errorf("refused: %v", err)
	}
	cut, _ := server(t, "")
	if err := warnBy(cut, 1); !errors.Is(err, ErrUncertain) {
		t.Errorf("cut off at the end: %v", err)
	}
	if err := warnBy(New(Config{}, slog.New(slog.DiscardHandler)), 1); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("no server: %v", err)
	}
}
