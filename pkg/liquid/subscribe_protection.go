package liquid

import (
	"html"
	"strings"
)

// subscribeProtectionScriptPath is where the notification center serves the script that adds
// a Turnstile token to the blog's subscribe requests.
const subscribeProtectionScriptPath = "/notification-center/subscribe-protection.js"

// InjectSubscribeProtectionScript inserts the sign-up protection script before the last
// closing </body> of a rendered blog page, or appends it when there is none. The script reads
// its settings from the tag: the workspace, the Turnstile site key, and the origins whose
// /subscribe it protects. The src is relative: the blog is served on the domain that serves
// the script.
func InjectSubscribeProtectionScript(rendered, workspaceID, siteKey, endpoint string) string {
	var tag strings.Builder
	tag.WriteString(`<script src="`)
	tag.WriteString(subscribeProtectionScriptPath)
	tag.WriteString(`" data-workspace-id="`)
	tag.WriteString(html.EscapeString(workspaceID))
	tag.WriteString(`" data-site-key="`)
	tag.WriteString(html.EscapeString(siteKey))
	tag.WriteString(`" data-endpoint="`)
	tag.WriteString(html.EscapeString(endpoint))
	tag.WriteString(`" defer></script>`)
	tag.WriteString("\n")

	idx := lastIndexASCIIFold(rendered, "</body")
	if idx == -1 {
		return rendered + tag.String()
	}
	return rendered[:idx] + tag.String() + rendered[idx:]
}

// lastIndexASCIIFold returns the byte offset of the last occurrence of the ASCII needle in s,
// ignoring ASCII case, or -1. It compares bytes, so its offsets stay right where lowering the
// whole string would change its length in bytes.
func lastIndexASCIIFold(s, needle string) int {
	for i := len(s) - len(needle); i >= 0; i-- {
		match := true
		for j := 0; j < len(needle); j++ {
			c := s[i+j]
			if 'A' <= c && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != needle[j] {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
