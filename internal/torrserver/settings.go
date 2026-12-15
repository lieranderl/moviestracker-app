package torrserver

import "encoding/json"

// Fields is a TorrServer settings object as raw JSON fields. Keeping the
// raw form means a save sends back every field, including ones this client
// does not know (TorrServer replaces the whole object on save).
type Fields map[string]json.RawMessage

// Int returns an integer field, 0 when absent.
func (f Fields) Int(key string) int {
	var n float64
	_ = json.Unmarshal(f[key], &n)
	return int(n)
}

// Int64 returns an integer field that may exceed int32 (byte sizes).
func (f Fields) Int64(key string) int64 {
	var n float64
	_ = json.Unmarshal(f[key], &n)
	return int64(n)
}

// Bool returns a boolean field, false when absent.
func (f Fields) Bool(key string) bool {
	var b bool
	_ = json.Unmarshal(f[key], &b)
	return b
}

// String returns a string field, "" when absent.
func (f Fields) String(key string) string {
	var s string
	_ = json.Unmarshal(f[key], &s)
	return s
}
