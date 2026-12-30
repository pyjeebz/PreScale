package redact

import (
	"bytes"
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// BenchmarkBody shows the cost of masking a few MB, which a replay does for every call.
func BenchmarkBody(b *testing.B) {
	const size = 3 << 20
	fill := func(line func(i int) string, sep string) string {
		var s strings.Builder
		for i := 0; s.Len() < size; i++ {
			if i > 0 {
				s.WriteString(sep)
			}
			s.WriteString(line(i))
		}
		return s.String()
	}
	row := func(i int) string {
		return fmt.Sprintf(`{"id":"ord_%d","sort_key":%d,"customer":{"name":"Ada Lovelace","email":"ada%d@example.com"},"url":"https://shop.test/orders/%d?page=2","note":"Leave it at the door, please.","paid":true}`, i, i, i, i)
	}
	binary := make([]byte, size)
	rand.New(rand.NewSource(1)).Read(binary)
	for _, tt := range []struct {
		name, contentType string
		body              []byte
	}{
		{"json", "application/json", []byte("[" + fill(row, ",") + "]")},
		{"events", "text/event-stream", []byte(fill(func(i int) string { return "data: " + row(i) + "\n" }, "\n"))},
		{"prompt", "application/json", []byte(`{"messages":[{"role":"user","content":"` + fill(func(int) string { return "The quick brown fox: it jumps over a = b, and then rests" }, `\n`) + `"}]}`)},
		{"html", "text/html", []byte(fill(func(i int) string { return fmt.Sprintf(`<li class="item"><a href="/p/%d?x=1">Item %d</a></li>`, i, i) }, "\n"))},
		{"base64", "application/json", []byte(`{"image":"` + strings.Repeat("iVBORw0KGgoAAAANSUhEUg+/", size/24) + `"}`)},
		{"binary", "application/octet-stream", binary},
		{"form", "application/x-www-form-urlencoded", []byte(fill(func(i int) string { return fmt.Sprintf("line_items[%d][price]=price_%d", i, i) }, "&"))},
		{"upload", "multipart/form-data; boundary=x", bytes.Join([][]byte{[]byte("--x\r\nContent-Disposition: form-data; name=\"file\"; filename=\"a\"\r\n\r\n"), binary, []byte("\r\n--x--\r\n")}, nil)},
	} {
		b.Run(tt.name, func(b *testing.B) {
			b.SetBytes(int64(len(tt.body)))
			for b.Loop() {
				New().Body(tt.contentType, tt.body)
			}
		})
	}
}
