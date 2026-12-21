package wps

import (
	"context"
	"fmt"
	"strconv"
)

const (
	teamGroupsPageSize = 100
	teamGroupsMaxPages = 50
)

// getTeamGroups lists the teams (团队) the current user can access in the
// company. Team documents live in the same groups/files API as company
// private documents, but the private groups endpoint does not return these
// teams, so they have to be queried separately.
func (d *Wps) getTeamGroups(ctx context.Context) ([]Group, error) {
	groups := make([]Group, 0)
	seen := make(map[int64]struct{})
	offset := 0

	for page := 0; page < teamGroupsMaxPages; page++ {
		var resp teamGroupsResp
		r, err := d.request(ctx).
			SetQueryParam("companyid", strconv.FormatInt(d.login.CompanyID, 10)).
			SetQueryParam("with_external_type", "true").
			SetQueryParam("offset", strconv.Itoa(offset)).
			SetQueryParam("count", strconv.Itoa(teamGroupsPageSize)).
			SetResult(&resp).
			SetError(&resp).
			Get(d.driveURL("/api/v5/groups"))
		if err != nil {
			return nil, err
		}
		if err := checkAPI(r, resp.apiResult); err != nil {
			return nil, fmt.Errorf("failed to get team groups: %w", err)
		}
		for _, raw := range resp.Groups {
			g := raw.toGroup()
			if g.GroupID == 0 {
				continue
			}
			if _, ok := seen[g.GroupID]; ok {
				continue
			}
			seen[g.GroupID] = struct{}{}
			groups = append(groups, g)
		}
		if len(resp.Groups) == 0 {
			return groups, nil
		}
		offset += len(resp.Groups)
	}
	return nil, fmt.Errorf("too many pages while listing team groups")
}
