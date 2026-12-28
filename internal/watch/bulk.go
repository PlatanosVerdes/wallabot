package watch

import (
	"slices"
	"sort"
	"strings"
	"time"
)

// BulkSeller posts so much in one search that the chat is asked about them before any alert.
type BulkSeller struct {
	ID    string
	Title string
	URL   string
	City  string
	Count int
}

// The states of a bulk seller in a search; the asked ones are followed by when.
// Until bulkAnswered their listings wait out of the queue.
const (
	bulkToAsk    = "to_ask"
	bulkAsked    = "asked "
	bulkToRepeat = "to_repeat"
	bulkRepeated = "repeated "
	bulkIgnored  = "ignored"
	bulkAnswered = "answered"
)

// bulkPerMessage keeps the question short; the rest are asked next round.
const bulkPerMessage = 5

// What waits for an answer is bounded, so nobody's silence fills the disk. The newest stay.
const (
	waitingPerSeller = 20
	waitingPerChat   = 100
)

// bulkAskAgain repeats a question nobody answered, and after a second one silences the seller.
const bulkAskAgain = 7 * 24 * time.Hour

func bulkKey(searchID, seller string) string { return searchID + ":" + seller }

func (s *Seen) bulkPending(searchID, seller string) bool {
	state := s.Bulk[bulkKey(searchID, seller)]
	return state != "" && state != bulkAnswered
}

func (s *Seen) setBulk(searchID, seller, state string) {
	if s.Bulk == nil {
		s.Bulk = map[string]string{}
	}
	s.Bulk[bulkKey(searchID, seller)] = state
}

// AnswerBulk settles the question for good; what was waiting joins the queue, or is forgotten when dropped.
func (s *Seen) AnswerBulk(searchID, seller string, drop bool) {
	s.setBulk(searchID, seller, bulkAnswered)
	if !drop {
		return
	}
	for i := range s.Records {
		if rec := &s.Records[i]; rec.SearchID == searchID && rec.UserID == seller {
			rec.Waiting = nil
		}
	}
}

// noteBulk moves a seller with something new to the next step: asked, asked again a week later, ignored twice.
func (s *Seen) noteBulk(searchID, seller string, now time.Time) {
	state := s.Bulk[bulkKey(searchID, seller)]
	lately := func(asked string) bool {
		at, err := time.Parse(time.RFC3339, strings.TrimPrefix(state, asked))
		return err == nil && now.Sub(at) <= bulkAskAgain
	}
	switch {
	case state == "":
		s.setBulk(searchID, seller, bulkToAsk)
	case strings.HasPrefix(state, bulkRepeated) && !lately(bulkRepeated):
		s.setBulk(searchID, seller, bulkIgnored)
	// The first version wrote "asked" without a time.
	case strings.HasPrefix(state, "asked") && !lately(bulkAsked):
		s.setBulk(searchID, seller, bulkToRepeat)
	}
}

// markAsked records that the question went out.
func (s *Seen) markAsked(searchID, seller string, now time.Time) {
	state := bulkAsked
	if s.Bulk[bulkKey(searchID, seller)] == bulkToRepeat {
		state = bulkRepeated
	}
	s.setBulk(searchID, seller, state+now.Format(time.RFC3339))
}

func (s *Seen) trimWaiting() {
	var waiting []int
	for i, rec := range s.Records {
		if rec.Waiting != nil {
			waiting = append(waiting, i)
		}
	}
	sort.SliceStable(waiting, func(a, b int) bool {
		return s.Records[waiting[a]].FirstSeen.After(s.Records[waiting[b]].FirstSeen)
	})
	total, perSeller := 0, map[string]int{}
	for _, i := range waiting {
		rec := &s.Records[i]
		if total == waitingPerChat || perSeller[rec.UserID] == waitingPerSeller {
			rec.Waiting = nil
			continue
		}
		total++
		perSeller[rec.UserID]++
	}
}

// tag ties a listing to its search by id, which a rename does not change.
func (s *Seen) tag(id, searchID string) {
	if i, ok := s.index[id]; ok && s.Records[i].SearchID == "" {
		s.Records[i].SearchID = searchID
	}
}

// sellerCounts answers how many listings of a search each seller has posted.
func (s *Seen) sellerCounts(search Search) map[string]int {
	counts := map[string]int{}
	for _, rec := range s.Records {
		if (rec.SearchID == search.ID || rec.SearchID == "" && rec.Search == search.Name) && rec.UserID != "" {
			counts[rec.UserID]++
		}
	}
	return counts
}

// bulkIn answers the sellers of a search in any of the given states, most listings first.
func (s *Seen) bulkIn(searchID string, counts map[string]int, states ...string) []BulkSeller {
	last := map[string]BulkSeller{}
	for _, rec := range s.Records {
		if rec.Waiting == nil || rec.SearchID != searchID || !slices.Contains(states, s.Bulk[bulkKey(searchID, rec.UserID)]) {
			continue
		}
		last[rec.UserID] = BulkSeller{
			ID: rec.UserID, Title: rec.Title, URL: rec.Waiting.URL(), City: rec.City, Count: counts[rec.UserID],
		}
	}
	sellers := make([]BulkSeller, 0, len(last))
	for _, seller := range last {
		sellers = append(sellers, seller)
	}
	sort.Slice(sellers, func(i, j int) bool {
		if sellers[i].Count != sellers[j].Count {
			return sellers[i].Count > sellers[j].Count
		}
		return sellers[i].ID < sellers[j].ID
	})
	if len(sellers) > bulkPerMessage {
		sellers = sellers[:bulkPerMessage]
	}
	return sellers
}
