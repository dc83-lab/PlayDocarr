// Package words holds the small text helpers shared by every message a person
// reads: the HTTP API's texts, notifications and the CLI. It mirrors plural()
// in the web UI so the two never disagree on a count.
package words

import "strconv"

// Integer is any count a message may name.
type Integer interface {
	~int | ~int32 | ~int64 | ~uint | ~uint32 | ~uint64
}

// Count returns n followed by the singular or the plural noun: "1 film",
// "3 films". An empty many adds "s" to one; nouns that do not plural that way
// ("fix", "copy") pass their plural.
func Count[N Integer](n N, one, many string) string {
	var s string
	if n < 0 {
		s = strconv.FormatInt(int64(n), 10)
	} else {
		s = strconv.FormatUint(uint64(n), 10)
	}
	return s + " " + Noun(n, one, many)
}

// Noun returns the singular or the plural noun for n, without the number.
func Noun[N Integer](n N, one, many string) string {
	if n == 1 {
		return one
	}
	if many == "" {
		return one + "s"
	}
	return many
}
