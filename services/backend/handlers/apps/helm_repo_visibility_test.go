package apps

import (
	"testing"

	"justapps-backend/pkg/models"

	"github.com/google/uuid"
)

func TestHelmViewerCanViewRegistryChart(t *testing.T) {
	owner, other, space := uuid.New(), uuid.New(), uuid.New()
	anonymous := helmViewer{editorIDs: map[string]struct{}{}}
	ownerViewer := helmViewer{id: owner, role: "user", hasViewer: true, editorIDs: map[string]struct{}{}}
	otherViewer := helmViewer{id: other, role: "user", hasViewer: true, editorIDs: map[string]struct{}{}}
	spaceMember := helmViewer{id: other, role: "user", hasViewer: true, editorIDs: map[string]struct{}{"space:" + space.String(): {}}}

	personal := func(public bool) models.HelmChart {
		return models.HelmChart{OCIRepository: "users/x/demo", RegistryOwnerID: owner, RegistryPublic: public}
	}
	spaceChart := models.HelmChart{OCIRepository: "spaces/x/demo", RegistrySpaceID: space, RegistryPublic: true}

	cases := []struct {
		name   string
		viewer helmViewer
		chart  models.HelmChart
		want   bool
	}{
		{"public personal, anonymous", anonymous, personal(true), true},
		{"public personal, other user", otherViewer, personal(true), true},
		{"private personal, owner", ownerViewer, personal(false), true},
		{"private personal, other user", otherViewer, personal(false), false},
		{"private personal, anonymous", anonymous, personal(false), false},
		{"space chart is never public", otherViewer, spaceChart, false},
		{"space chart, member", spaceMember, spaceChart, true},
		{"app chart without app row", otherViewer, models.HelmChart{AppID: "missing"}, false},
		{"orphan non-registry chart", otherViewer, models.HelmChart{}, false},
	}
	for _, tc := range cases {
		if got := tc.viewer.canViewChart(tc.chart, nil); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
}
