package sample

import (
	"os"
	"os/user"
	"time"
)

// UserNames maps uids to user names for CgroupSampler and ProcSampler, caching successes and failures until
// Passwd's modification time changes. Not safe for concurrent use: on Linux both samplers run inline on the tick
// goroutine (run.go), one after the other.
//
// shortcut: users known only through NSS (sssd, LDAP) never resolve with CGO_ENABLED=0 and show as their uid; upgrade with a getent fallback if a host needs it.
type UserNames struct {
	Passwd string                          // "/etc/passwd" when empty
	Lookup func(uid string) (string, bool) // nil: os/user.LookupId

	names map[string]string // uid -> name; a failure stores the uid
	oks   map[string]bool
	mod   time.Time
}

// Name returns the user name for uid; on failure the uid itself and false.
func (u *UserNames) Name(uid string) (string, bool) {
	if n, ok := u.names[uid]; ok {
		return n, u.oks[uid]
	}
	lookup := u.Lookup
	if lookup == nil {
		lookup = func(uid string) (string, bool) {
			if x, err := user.LookupId(uid); err == nil {
				return x.Username, true
			}
			return "", false
		}
	}
	n, ok := lookup(uid)
	if !ok || n == "" {
		n, ok = uid, false
	}
	if u.names == nil {
		u.names, u.oks = map[string]string{}, map[string]bool{}
	}
	u.names[uid], u.oks[uid] = n, ok
	return n, ok
}

// Changed stats Passwd and, when its modification time differs from the previous call's, clears the cache and
// returns true. The first call returns true too (the cache starts empty, so that is harmless).
// A ProcSampler with its own cache never calls it, so that cache is never refreshed.
func (u *UserNames) Changed() bool {
	p := u.Passwd
	if p == "" {
		p = "/etc/passwd"
	}
	var mod time.Time
	if fi, err := os.Stat(p); err == nil {
		mod = fi.ModTime()
	}
	if mod.Equal(u.mod) {
		return false
	}
	u.mod, u.names, u.oks = mod, nil, nil
	return true
}
