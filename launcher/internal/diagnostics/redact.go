package diagnostics

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode/utf8"
)

var (
	emailPattern       = regexp.MustCompile(`(?i)[a-z0-9.!#$%&'*+/=?^_` + "`" + `{|}~-]+@[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?\.[a-z]{2,}`)
	bearerPattern      = regexp.MustCompile(`(?i)\b(bearer\s+)[a-z0-9._~+/=-]+`)
	secretPattern      = regexp.MustCompile(`(?i)\b(access[_-]?token|refresh[_-]?token|id[_-]?token|token|api[_-]?key|password|passwd|secret|authorization|cookie|set-cookie)(["']?\s*[=:]\s*)(?:"[^"\r\n]*"|'[^'\r\n]*'|[^\s,;"'}\]]+)`)
	privateKeyPattern  = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?(?:-----END [A-Z ]*PRIVATE KEY-----|$)`)
	unixHomePattern    = regexp.MustCompile(`/(home|Users)/[^/\s"'<>:]+`)
	windowsHomePattern = regexp.MustCompile(`(?i)[a-z]:[\\/]Users[\\/][^\\/\s"'<>:]+`)
	rootHomePattern    = regexp.MustCompile(`/root(?:/|\b)`)
	jwtPattern         = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{5,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b`)
)

// Redact removes common credentials, email addresses and user home prefixes.
// It is intentionally conservative and does not claim to recognize every secret.
func Redact(value string) string {
	value = strings.ToValidUTF8(value, "�")
	value = privateKeyPattern.ReplaceAllString(value, "[REDACTED_PRIVATE_KEY]")
	value = bearerPattern.ReplaceAllString(value, "${1}[REDACTED]")
	value = secretPattern.ReplaceAllString(value, "${1}${2}[REDACTED]")
	value = jwtPattern.ReplaceAllString(value, "[REDACTED_TOKEN]")
	value = emailPattern.ReplaceAllString(value, "[REDACTED_EMAIL]")
	value = windowsHomePattern.ReplaceAllString(value, `C:\Users\[USER]`)
	value = unixHomePattern.ReplaceAllString(value, "/${1}/[USER]")
	value = rootHomePattern.ReplaceAllString(value, "/[USER]/")
	return value
}

func sensitiveKey(key string) bool {
	key = strings.ToLower(strings.NewReplacer("_", "", "-", "", " ", "").Replace(key))
	if key == "key" {
		return true
	}
	for _, name := range []string{"token", "password", "passwd", "secret", "apikey", "authorization", "cookie", "privatekey", "credential"} {
		if strings.Contains(key, name) {
			return true
		}
	}
	return false
}

func redactValue(v any) any {
	switch v := v.(type) {
	case string:
		return Redact(v)
	case []any:
		for i := range v {
			v[i] = redactValue(v[i])
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, value := range v {
			if sensitiveKey(key) {
				out[Redact(key)] = "[REDACTED]"
			} else {
				out[Redact(key)] = redactValue(value)
			}
		}
		return out
	}
	return v
}

func marshalRedacted(value any) (json.RawMessage, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return redactJSON(data)
}

func redactJSON(data []byte) (json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	data, err := json.Marshal(redactValue(value))
	return json.RawMessage(data), err
}

func truncateUTF8(value string, size int) string {
	if len(value) <= size {
		return value
	}
	for size > 0 && !utf8.RuneStart(value[size]) {
		size--
	}
	return value[:size]
}
