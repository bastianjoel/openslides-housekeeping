package ghserv

import (
	"context"
	"fmt"
)

// CompareBranches compares two branches of an org repo and returns how many
// commits each side has that the other lacks: ahead counts the commits of
// head missing from base, behind the commits of base missing from head.
func (s *Service) CompareBranches(ctx context.Context, repo, base, head string) (ahead, behind int, err error) {
	cmp, resp, err := s.client.Repositories.CompareCommits(ctx, s.cfg.Org, repo, base, head, nil)
	if err != nil {
		return 0, 0, handleResponse(resp, err, fmt.Sprintf("compare %s..%s in %s/%s", short(base), short(head), s.cfg.Org, repo))
	}
	return cmp.GetAheadBy(), cmp.GetBehindBy(), nil
}
