package main

import (
	"html"
	"regexp"
	"strings"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/encaminha/backend"
)

// criteria an account must meet to turn the forward on. They are only checked
// when it is turned on: once on, it stays on until the person turns it off or
// the account stops being active (see blocked).
type criteria struct {
	MinAgeDays   int
	Avatar       bool // a picture that isn't the instance's default
	Bio          bool
	MinFields    int // profile metadata with a name and a value
	MinFollowers int
	MinPosts     int
}

// check is one criterion for one account.
type check struct {
	Key  string // age, avatar, bio, fields, followers, posts
	OK   bool
	Have int
	Need int
	// Missing is how many are left (posts, followers, fields).
	Missing int
	// Until is when the account reaches the minimum age.
	Until time.Time
}

const day = 24 * time.Hour

// evaluate lists the enabled criteria, in the order they are shown.
func (c criteria) evaluate(a adminAccount, now time.Time) []check {
	var out []check
	if c.MinAgeDays > 0 {
		until := a.CreatedAt.Add(time.Duration(c.MinAgeDays) * day)
		age := int(now.Sub(a.CreatedAt) / day)
		out = append(out, check{Key: "age", OK: !now.Before(until), Have: age, Need: c.MinAgeDays, Until: until})
	}
	if c.Avatar {
		out = append(out, check{Key: "avatar", OK: customAvatar(a.Account.Avatar)})
	}
	if c.Bio {
		out = append(out, check{Key: "bio", OK: plainText(a.Account.Note) != ""})
	}
	if c.MinFields > 0 {
		n := 0
		for _, f := range a.Account.Fields {
			if plainText(f.Name) != "" && plainText(f.Value) != "" {
				n++
			}
		}
		out = append(out, count("fields", n, c.MinFields))
	}
	if c.MinFollowers > 0 {
		out = append(out, count("followers", a.Account.FollowersCount, c.MinFollowers))
	}
	if c.MinPosts > 0 {
		out = append(out, count("posts", a.Account.StatusesCount, c.MinPosts))
	}
	return out
}

func count(key string, have, need int) check {
	c := check{Key: key, OK: have >= need, Have: have, Need: need}
	if !c.OK {
		c.Missing = need - have
	}
	return c
}

func allOK(cs []check) bool {
	for _, c := range cs {
		if !c.OK {
			return false
		}
	}
	return true
}

// customAvatar: Mastodon serves its default picture as .../avatars/original/missing.png.
func customAvatar(u string) bool {
	return u != "" && !strings.HasSuffix(strings.SplitN(u, "?", 2)[0], "/avatars/original/missing.png")
}

var tags = regexp.MustCompile(`<[^>]*>`)

// plainText is the visible text of Mastodon's HTML (bio, field values).
func plainText(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(html.UnescapeString(tags.ReplaceAllString(s, " "))), " "))
}

// blocked says why an account can't have a forward at all, or "". Unlike the
// criteria, this is checked again by the reconciliation: a forward ends when
// the account stops being an active, approved local account.
func blocked(a adminAccount) string {
	switch {
	case a.Domain != nil && *a.Domain != "":
		return "remote"
	case a.Suspended:
		return "suspended"
	case a.Disabled:
		return "disabled"
	case a.Silenced:
		return "silenced"
	case !a.Approved:
		return "unapproved"
	case !a.Confirmed:
		return "unconfirmed"
	case a.Email == "":
		return "no_email"
	}
	return ""
}

// localPart is the address for a username: Mastodon usernames are letters,
// digits and "_", case insensitive.
var usernameRe = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_.-]{0,62}[a-z0-9_])?$`)

func (c config) address(username string) (string, bool) {
	l := strings.ToLower(username)
	if !usernameRe.MatchString(l) || strings.Contains(l, "..") {
		return "", false
	}
	return l + "@" + c.domain, true
}

func (c config) isReserved(address string) bool {
	local, _, _ := strings.Cut(address, "@")
	return c.reserved[local]
}

// targetProblem says why the account's e-mail can't receive the forward, or "".
func (c config) targetProblem(email string) string {
	if backend.CheckTarget(email, c.domain) != nil {
		return "bad_target"
	}
	_, d, _ := strings.Cut(strings.ToLower(email), "@")
	for _, b := range c.blockedTargets {
		if d == b {
			return "bad_target"
		}
	}
	return ""
}

func ref(accountID string) string { return "encaminha:" + accountID }
