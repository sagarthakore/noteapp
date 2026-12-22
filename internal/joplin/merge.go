package joplin

// Merge combines two edits of the same item. Properties changed on one side
// only are taken from that side, so ticking a to-do here doesn't conflict
// with editing its text elsewhere. conflict is set when both sides changed the
// title, the text or the lock differently; merged is then not usable.
func Merge(base, local, remote *Item) (merged *Item, conflict bool) {
	merged = remote.Clone()
	pick := func(b, l, r string) (string, bool) {
		switch {
		case l == r || l == b:
			return r, false
		case r == b:
			return l, false
		}
		return l, true
	}
	var c bool
	if merged.Title, c = pick(base.Title, local.Title, remote.Title); c {
		return nil, true
	}
	if merged.Body, c = pick(base.Body, local.Body, remote.Body); c {
		return nil, true
	}
	for _, p := range local.Props {
		switch p.Key {
		case "updated_time", "user_updated_time":
			if local.Time(p.Key) > remote.Time(p.Key) {
				merged.Set(p.Key, p.Value)
			}
			continue
		}
		v, both := pick(base.Get(p.Key), p.Value, remote.Get(p.Key))
		if both && (p.Key == "is_locked" || p.Key == "encryption_applied" || p.Key == "encryption_cipher_text") {
			return nil, true
		}
		if v != remote.Get(p.Key) {
			merged.Set(p.Key, v)
		}
	}
	return merged, false
}

// SameContent reports whether two versions differ in nothing but timestamps.
func SameContent(a, b *Item) bool {
	if a.Title != b.Title || a.Body != b.Body {
		return false
	}
	same := func(a, b *Item) bool {
		for _, p := range a.Props {
			if p.Key != "updated_time" && p.Key != "user_updated_time" && p.Value != b.Get(p.Key) {
				return false
			}
		}
		return true
	}
	return same(a, b) && same(b, a)
}
