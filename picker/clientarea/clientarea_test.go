package clientarea

import "testing"

func TestContentWidth(t *testing.T) {
	for _, tc := range []struct{ cw, sidebar, want int }{
		{200, 36, 164},
		{200, 0, 200},
		{200, -5, 200},
		{37, 36, 1},
		{36, 36, 36},
		{30, 36, 30},
		{200, 250, 200},
	} {
		if got := ContentWidth(tc.cw, tc.sidebar); got != tc.want {
			t.Errorf("ContentWidth(%d, %d) = %d, want %d", tc.cw, tc.sidebar, got, tc.want)
		}
	}
}
