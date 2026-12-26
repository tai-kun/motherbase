package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

type envelope struct {
	Status     int               `json:"status,omitempty"`
	Headers    map[string]string `json:"headers,omitempty"`
	Body       string            `json:"body,omitempty"`
	BodyBase64 string            `json:"body_base64,omitempty"`
}

var sink uint64

func main() {
	mode := os.Getenv("GUEST_MODE")
	switch mode {
	case "loop":
		for {
			sink++
		}
	case "sleep":
		time.Sleep(30 * time.Second)
	case "oom":
		var chunks [][]byte
		for {
			chunk := make([]byte, 1<<20)
			for i := 0; i < len(chunk); i += 4096 {
				chunk[i] = byte(i)
			}
			chunks = append(chunks, chunk)
		}
	case "exit7":
		os.Exit(7)
	case "badjson":
		_, _ = os.Stdout.WriteString("this is not json")
		return
	case "minimal":
		_, _ = os.Stdout.WriteString(`{"body":"default-status"}`)
		return
	case "stderr":
		_, _ = os.Stderr.WriteString("guest stderr diagnostic\n")
		os.Exit(3)
	case "binary":
		emit(envelope{
			Status:     206,
			Headers:    map[string]string{"Content-Type": "application/octet-stream", "X-Guest": "binary"},
			BodyBase64: base64.StdEncoding.EncodeToString([]byte{0, 1, 2, 255}),
		})
		return
	case "large":
		size := 1024
		emit(envelope{Status: 200, Body: strings.Repeat("x", size)})
		return
	}

	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "read stdin:", err)
		os.Exit(1)
	}
	payload := map[string]any{
		"method":   os.Getenv("MB_METHOD"),
		"path":     os.Getenv("MB_PATH"),
		"query":    os.Getenv("MB_QUERY"),
		"headers":  os.Getenv("MB_HEADERS_JSON"),
		"body":     string(input),
		"secret":   os.Getenv("TEST_SECRET"),
		"env":      os.Getenv("CUSTOM_ENV"),
		"workload": os.Getenv("MOTHERBASE_WORKLOAD"),
		"binding":  os.Getenv("MOTHERBASE_BINDING_DB"),
		"args":     os.Args,
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		fmt.Fprintln(os.Stderr, "marshal:", err)
		os.Exit(1)
	}
	emit(envelope{
		Status:  201,
		Headers: map[string]string{"Content-Type": "application/json", "X-Guest": "echo"},
		Body:    string(encoded),
	})
}

func emit(env envelope) {
	data, err := json.Marshal(env)
	if err != nil {
		fmt.Fprintln(os.Stderr, "marshal envelope:", err)
		os.Exit(1)
	}
	_, _ = os.Stdout.Write(data)
}
