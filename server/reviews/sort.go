package reviews

import (
	"github.com/GoreeCloud/review/server/policies"
	"sort"
)

func sortReviews(s *policies.Snapshot) {
	sort.Slice(s.Reviews, func(i, j int) bool { return s.Reviews[i].Actor < s.Reviews[j].Actor })
	sort.Slice(s.Checks, func(i, j int) bool { return s.Checks[i].Name < s.Checks[j].Name })
}
