package liquid

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

const protectionTag = `<script src="/notification-center/subscribe-protection.js" data-workspace-id="ws1" data-site-key="0x4AAA" data-endpoint="https://blog.example.com" defer></script>`

func TestInjectSubscribeProtectionScript(t *testing.T) {
	cases := []struct {
		name     string
		rendered string
		want     string
	}{
		{"before the closing body", "<html><body><p>Hi</p></body></html>", "<html><body><p>Hi</p>" + protectionTag + "\n</body></html>"},
		{"before the last closing body", "<body>a</body>b</body>", "<body>a</body>b" + protectionTag + "\n</body>"},
		{"an upper-case closing body", "<BODY>x</BODY>", "<BODY>x" + protectionTag + "\n</BODY>"},
		{"a mixed-case closing body", "<body>x</BoDy >", "<body>x" + protectionTag + "\n</BoDy >"},
		{"appended without a closing body", "<p>fragment</p>", "<p>fragment</p>" + protectionTag + "\n"},
		// "İ" lowers to a different number of bytes, so a search on a lowered copy would cut at the wrong place.
		{"a character whose lower case has another byte length", "<body>İİİ</body>", "<body>İİİ" + protectionTag + "\n</body>"},
		{"invalid UTF-8 before the closing body", "<body>\xff\xfe</body>", "<body>\xff\xfe" + protectionTag + "\n</body>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := InjectSubscribeProtectionScript(tc.rendered, "ws1", "0x4AAA", "https://blog.example.com")
			assert.Equal(t, tc.want, got)
		})
	}

	t.Run("attributes are escaped", func(t *testing.T) {
		got := InjectSubscribeProtectionScript("<body></body>", `ws"1`, `<key>`, `https://a.example "x`)
		assert.Contains(t, got, `data-workspace-id="ws&#34;1"`)
		assert.Contains(t, got, `data-site-key="&lt;key&gt;"`)
		assert.Contains(t, got, `data-endpoint="https://a.example &#34;x"`)
		assert.Equal(t, 1, strings.Count(got, "<script"))
	})
}
