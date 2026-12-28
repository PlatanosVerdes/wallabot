package watch

import "sort"

// BulkSeller posts so much in one search that the chat is asked about them before any alert.
type BulkSeller struct {
	ID    string
	Title string
	URL   string
	City  string
	Count int
}

// The states of a bulk seller in a search. Until bulkAnswered their listings wait out of the queue.
const (
	bulkToAsk    = "to_ask"
	bulkAsked    = "asked"
	bulkAnswered = "answered"
)

// bulkPerMessage keeps the question under Telegram's 4096 characters; the rest are asked next round.
const bulkPerMessage = 8

func bulkKey(searchID, seller string) string { return searchID + ":" + seller }

func (s *Seen) bulkPending(searchID, seller string) bool {
	state := s.Bulk[bulkKey(searchID, seller)]
	return state == bulkToAsk || state == bulkAsked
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

// sellerCounts answers how many listings of a search each seller has posted.
func (s *Seen) sellerCounts(search string) map[string]int {
	counts := map[string]int{}
	for _, rec := range s.Records {
		if rec.Search == search && rec.UserID != "" {
			counts[rec.UserID]++
		}
	}
	return counts
}

// bulkToAsk answers the sellers of a search nobody was asked about yet, most listings first.
func (s *Seen) bulkToAsk(searchID string, counts map[string]int) []BulkSeller {
	last := map[string]BulkSeller{}
	for _, rec := range s.Records {
		if rec.Waiting == nil || rec.SearchID != searchID || s.Bulk[bulkKey(searchID, rec.UserID)] != bulkToAsk {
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
