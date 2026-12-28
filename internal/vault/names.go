package vault

import (
	"regexp"
	"strings"
)

var (
	reCamel   = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	reNoAlnum = regexp.MustCompile(`[^a-z0-9]+`)
	reSecret  = regexp.MustCompile(`(?:password|passwd|passphrase|passcode|secret|token|apikey|secretkey|privatekey|accesskey|accesskeyid|credentials?|authorization|cookie|connectionstring|jwt)$|(?:^|_)(?:pass|pwd|pin|otp|cvv)$`)
	rePaging  = regexp.MustCompile(`(?:page|next|cursor|continuation|scroll|sync|resume)_?token$`)
	reSuffix  = regexp.MustCompile(`_(?:hash|value|enc|encrypted|b64|base64|plain|old|new|[0-9]+)$`)
)

// SecretName reports whether something by this name holds a credential.
func SecretName(name string) bool {
	if len(name) > 200 {
		return false
	}
	n := strings.Trim(reNoAlnum.ReplaceAllString(strings.ToLower(reCamel.ReplaceAllString(name, "${1}_${2}")), "_"), "_")
	n = reSuffix.ReplaceAllString(n, "")
	if rePaging.MatchString(n) {
		return false
	}
	return reSecret.MatchString(n) || reSecret.MatchString(strings.ReplaceAll(n, "_", ""))
}

// Pair recognises {"name": "DB_PASSWORD", "value": "…"} and its relatives.
func Pair(m map[string]any) (name, valueKey string, ok bool) {
	for _, k := range []string{"name", "key", "k", "Name", "Key"} {
		if s, is := m[k].(string); is {
			name = s
			break
		}
	}
	for _, k := range []string{"value", "v", "val", "Value"} {
		if _, is := m[k]; is && name != "" {
			return name, k, true
		}
	}
	return "", "", false
}
