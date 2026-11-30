package speech

import (
	"fmt"
	"strings"
	"testing"
)

func TestTemplatesFormatWithTheirPickersArguments(t *testing.T) {
	const drink, name, count, index, size = "latte", "Ada", 3, 2, 3
	for _, tc := range []struct {
		table     string
		templates []string
		args      []any
	}{
		{"orderReceivedAnonymous", orderReceivedAnonymous, []any{drink}},
		{"orderReceivedNamed", orderReceivedNamed, []any{drink, name}},
		{"greetingsAnonymous", greetingsAnonymous, []any{drink}},
		{"greetingsNamed", greetingsNamed, []any{drink, name}},
		{"almostReadyAnonymous", almostReadyAnonymous, nil},
		{"drinkReadyAnonymous", drinkReadyAnonymous, []any{drink}},
		{"drinkReadyNamed", drinkReadyNamed, []any{drink, name}},
		{"drinkReadyBatchAnonymous", drinkReadyBatchAnonymous, []any{drink, "", index, size}},
		{"drinkReadyBatchNamed", drinkReadyBatchNamed, []any{drink, name, index, size}},
		{"unsupportedDrink", unsupportedDrink, []any{drink}},
		{"orderReceivedBatchAnonymous", orderReceivedBatchAnonymous, []any{count, drink + "s"}},
		{"orderReceivedBatchNamed", orderReceivedBatchNamed, []any{count, drink + "s", name}},
		{"orderCancelledAnonymous", orderCancelledAnonymous, []any{drink}},
		{"orderCancelledNamed", orderCancelledNamed, []any{drink, name}},
		{"orderFailedAnonymous", orderFailedAnonymous, []any{drink}},
		{"orderFailedNamed", orderFailedNamed, []any{drink, name}},
	} {
		for i, tmpl := range tc.templates {
			var got string
			if tc.args == nil {
				got = tmpl
			} else {
				got = fmt.Sprintf(tmpl, tc.args...)
			}
			if strings.Contains(got, "%!") || strings.Contains(got, "%[") {
				t.Errorf("%s[%d] = %q: bad format verb for its picker's arguments", tc.table, i, got)
			}
		}
	}
}
