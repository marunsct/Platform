// SPDX-License-Identifier: Apache-2.0

package resp

import (
	"bufio"
	"reflect"
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	parse := func(s string) (any, error) {
		return (&Conn{r: bufio.NewReader(strings.NewReader(s))}).read(0)
	}
	for in, want := range map[string]any{
		"+OK\r\n": "OK", "-ERR no\r\n": Error("ERR no"), ":-7\r\n": int64(-7), "$-1\r\n": nil, "*-1\r\n": nil,
		"$4\r\na\r\nb\r\n": "a\r\nb", "*2\r\n$1\r\nx\r\n*1\r\n:1\r\n": []any{"x", []any{int64(1)}}, "*0\r\n": []any{},
	} {
		if got, err := parse(in); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %#v %v, want %#v", in, got, err, want)
		}
	}
	// what is malformed, cut off or larger than allowed is an error, not an allocation or a panic
	for _, in := range []string{"", "\r\n", "?1\r\n", "$x\r\n", "$-2\r\n", "$999999999999\r\n", "$5\r\nab\r\n",
		"*999999999999\r\n", "*2\r\n:1\r\n", strings.Repeat("*1\r\n", 20) + ":1\r\n", "+" + strings.Repeat("a", 1<<16)} {
		if got, err := parse(in); err == nil {
			t.Errorf("%.20q: %v", in, got)
		}
	}
}
