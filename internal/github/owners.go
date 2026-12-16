package github

import (
	"slices"
	"strings"
)

// An owner set is the GitHub owners (orgs or users) whose repos ccs watch
// and ccs prs cover, kept as one string so a state or fetch written before
// --owner took several still reads: the owners lowercased (GitHub's owner
// names ignore case), sorted, without repeats, joined by commas. "" is
// every owner. A different order or spelling is the same set.

// ownerList is set's owners, nil for every owner. It reads any spelling
// (an older state's, a flag's), so it canonicalises too.
func ownerList(set string) []string {
	var out []string
	for _, o := range strings.Split(set, ",") {
		if o = strings.ToLower(strings.TrimSpace(o)); o != "" && !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	slices.Sort(out)
	return out
}

// OwnerSet is set in its one spelling.
func OwnerSet(set string) string { return strings.Join(ownerList(set), ",") }

// sameOwners says a and b name the same owners, however spelled.
func sameOwners(a, b string) bool { return OwnerSet(a) == OwnerSet(b) }

// ownersCover says set's repos include repo (owner/name); every owner's do
// when set is "".
func ownersCover(set, repo string) bool {
	owners := ownerList(set)
	if len(owners) == 0 {
		return true
	}
	owner, _, _ := strings.Cut(repo, "/")
	return slices.Contains(owners, strings.ToLower(owner))
}

// ownerText is set for people: its owners, or "any owner".
func ownerText(set string) string {
	if owners := ownerList(set); len(owners) > 0 {
		return strings.Join(owners, ", ")
	}
	return "any owner"
}

// ownersFlag is --owner: given more than once, or with commas
// (--owner a,b --owner c), it adds to the set, which it keeps in its one
// spelling in *set.
type ownersFlag struct{ set *string }

func (f ownersFlag) String() string {
	if f.set == nil {
		return ""
	}
	return *f.set
}

func (f ownersFlag) Set(s string) error {
	*f.set = OwnerSet(*f.set + "," + s)
	return nil
}
