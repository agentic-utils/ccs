package tui

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/agentic-utils/ccs/internal/sessions"
)

// The colon cannot occur in an actual list name. A custom list called
// "done" stays independent of the completed items on todos.
const (
	todosKey     = sessions.DefaultList
	progressKey  = todosKey + ":in-progress"
	blockedKey   = todosKey + ":blocked"
	doneKey      = todosKey + ":done"
	cancelledKey = todosKey + ":cancelled"
)

func listNameFor(key string) string {
	name, _, _ := strings.Cut(key, ":")
	return name
}

func todoStatus(t sessions.Item, now time.Time) string {
	switch {
	case t.IsCancelled():
		return cancelledKey
	case t.IsDone():
		return doneKey
	case t.Blocked(now):
		return blockedKey
	case t.InProgress:
		return progressKey
	default:
		return todosKey
	}
}

// listViewData is the subset counted and drawn on a particular tab.
// Share the tree walk and sort across all five views. Only the owner's
// list keeps history here. Open work includes children, as before.
func (m model) listViewData(key string) *listTabData {
	name := listNameFor(key)
	data := m.listTabData(name)
	if name != todosKey {
		return data
	}
	now := m.listPop.asOf
	views := data.status
	if views == nil {
		views = map[string]*listTabData{todosKey: {}, progressKey: {}, blockedKey: {}, doneKey: {}, cancelledKey: {}}
		for _, item := range data.own {
			v := views[todoStatus(item.Item, now)]
			v.own = append(v.own, item)
			v.count++
		}
		for _, group := range data.groups {
			for _, status := range []string{todosKey, progressKey, blockedKey} {
				part := group
				part.Items = nil
				for _, item := range group.Items {
					if todoStatus(item, now) == status {
						part.Items = append(part.Items, item)
					}
				}
				if len(part.Items) > 0 {
					v := views[status]
					v.groups = append(v.groups, part)
					v.count += len(part.Items)
				}
			}
		}
		for _, status := range []string{doneKey, cancelledKey} {
			slices.SortStableFunc(views[status].own, func(a, b listEntry) int {
				if when := b.Done.Compare(a.Done); when != 0 {
					return when
				}
				return cmp.Compare(b.ID, a.ID)
			})
		}
		data.status = views
	}
	return views[key]
}

func (m model) listViewKey() string {
	if key, ok := strings.CutPrefix(m.linksTab, tabListPrefix); ok {
		return key
	}
	return m.listPop.owner.List
}

func (m model) todoTabNames() []string {
	names := []string{todosKey}
	if m.listPop == nil {
		return names
	}
	for _, key := range []string{progressKey, blockedKey, doneKey, cancelledKey} {
		// Keep an emptied tab until the reader leaves it. A tick can clear
		// the last blocker while the user is typing a filter.
		if m.linksTab == tabListPrefix+key || m.listTabCount(key) > 0 {
			names = append(names, key)
		}
	}
	return names
}

// A new completion goes at the top. A reader who has moved into
// the list should stay on the same task, even across a tab switch.
type todoBookmark struct {
	source  sessions.ListOwner
	id      int
	created time.Time
}

func (m model) readingTodo() todoBookmark {
	if !isListTab(m.linksTab) || m.listPop == nil || m.listPop.owner.List != todosKey {
		return todoBookmark{}
	}
	// Even before the first arrow key, Enter opens the first filtered
	// match. A new item above it must not redirect that action.
	if m.linksInput.Value() == "" && !m.linksNavigating && m.linksCursor == 0 && m.linksSub == 0 {
		return todoBookmark{}
	}
	rows := m.linksShown()
	if m.linksCursor >= 0 && m.linksCursor < len(rows) {
		row := rows[m.linksCursor]
		if row.item != nil {
			return todoBookmark{row.item.source, row.item.item.ID, row.item.item.Created}
		}
	}
	return todoBookmark{}
}

// The first edit after a rename moves the whole list. Only follow a
// disappeared key to a unique copy of the same task. Two lists kept
// under different names can have the same owner and item numbers.
func (mark todoBookmark) currentSource(lists sessions.ListsFile) sessions.ListOwner {
	source := mark.source
	if source.ID == "" || lists.Sessions[source.Name] != nil {
		return source
	}
	var found string
	for name, set := range lists.Sessions {
		if set == nil || set.OwnerID != source.ID {
			continue
		}
		list := set.List(source.List)
		if list == nil {
			continue
		}
		for _, it := range list.Items {
			if it.ID != mark.id || !it.Created.Equal(mark.created) {
				continue
			}
			if found != "" {
				return source
			}
			found = name
		}
	}
	if found != "" {
		source.Name = found
	}
	return source
}

func (m *model) followTodo(mark todoBookmark) {
	if mark.id == 0 {
		return
	}
	mark.source = mark.currentSource(m.lists)
	rows := m.linksShown()
	for i, row := range rows {
		if row.item != nil && row.item.source == mark.source && row.item.item.ID == mark.id && row.item.item.Created.Equal(mark.created) {
			m.linksTop = max(0, m.linksTop+i-m.linksCursor)
			m.linksCursor = i
			return
		}
	}
	m.linksCursor = min(m.linksCursor, max(0, len(rows)-1))
	m.linksSub = 0
}
