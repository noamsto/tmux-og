package focus

import (
	"context"
	"errors"
	"strings"
)

type call struct {
	Dir   string
	Unset []string
	Argv  string
	Fg    bool
}

type reply struct {
	out string
	err error
}

// fake answers by the longest registered argv prefix; unknown calls fail.
type fake struct {
	calls   []call
	replies map[string]reply
	fgErr   error
}

func newFake(r map[string]reply) *fake { return &fake{replies: r} }

func (f *fake) deps(inTmux bool) Deps {
	return Deps{
		InTmux: inTmux,
		Run: func(_ context.Context, dir string, unset []string, argv ...string) (string, string, error) {
			joined := strings.Join(argv, " ")
			f.calls = append(f.calls, call{dir, unset, joined, false})
			best, found := "", false
			for k := range f.replies {
				if strings.HasPrefix(joined, k) && (!found || len(k) > len(best)) {
					best, found = k, true
				}
			}
			if !found {
				return "", "no fake reply", errors.New("unexpected call")
			}
			r := f.replies[best]
			return r.out, "", r.err
		},
		Foreground: func(_ context.Context, dir string, unset []string, argv ...string) error {
			f.calls = append(f.calls, call{dir, unset, strings.Join(argv, " "), true})
			return f.fgErr
		},
	}
}

func (f *fake) argvs() []string {
	out := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		out = append(out, c.Argv)
	}
	return out
}
