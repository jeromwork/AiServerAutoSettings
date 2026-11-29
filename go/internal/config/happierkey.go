package config

import (
	"encoding/json"
	"regexp"
	"strings"
)

var happierKeyRe = regexp.MustCompile(`^(?:[A-Z2-7]{5}-){10}[A-Z2-7][AQ]$`)

// NormalizeHappierKey приводит ключ восстановления Happier к виду XXXXX-...: верхний регистр, пробелы убраны.
// Формат: 10 групп по 5 знаков base32 и хвост из 2 знаков (последний — A или Q).
func NormalizeHappierKey(s string) (string, bool) {
	s = strings.ToUpper(strings.Join(strings.Fields(s), ""))
	if !strings.Contains(s, "-") && len(s) == 52 { // ключ без дефисов
		var b strings.Builder
		for i := 0; i < len(s); i += 5 {
			if i > 0 {
				b.WriteByte('-')
			}
			b.WriteString(s[i:min(i+5, len(s))])
		}
		s = b.String()
	}
	if !happierKeyRe.MatchString(s) {
		return "", false
	}
	return s, true
}

// HappierKeyFrom достаёт ключ из расшифрованного секрета (JSON-строка).
func HappierKeyFrom(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return NormalizeHappierKey(s)
}
