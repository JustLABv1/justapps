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

func TestSpaceChartOfPublishedApp(t *testing.T) {
	space, otherSpace, owner := uuid.New(), uuid.New(), uuid.New()
	chart := models.HelmChart{AppID: "demo", OCIRepository: "spaces/x/charts/demo", RegistryOwnerID: owner, RegistrySpaceID: space}
	inSpace := models.Apps{ID: "demo", OwnerID: owner, SpaceID: &space, Status: "published"}
	published := models.Apps{ID: "demo", OwnerID: owner, Status: "published"}
	hidden := models.Apps{ID: "demo", OwnerID: owner, Status: "published", IsHidden: true}

	anonymous := helmViewer{editorIDs: map[string]struct{}{}}
	stranger := helmViewer{id: uuid.New(), role: "user", hasViewer: true, editorIDs: map[string]struct{}{}}
	member := helmViewer{id: uuid.New(), role: "user", hasViewer: true, editorIDs: map[string]struct{}{"space:" + space.String(): {}}}
	foreignAccount := serviceAccountViewer(models.SpaceServiceAccount{ID: uuid.New(), SpaceID: otherSpace, Access: models.ServiceAccountPull})
	ownAccount := serviceAccountViewer(models.SpaceServiceAccount{ID: uuid.New(), SpaceID: space, Access: models.ServiceAccountPull})

	cases := []struct {
		name   string
		viewer helmViewer
		app    models.Apps
		want   bool
	}{
		{"app in Space, stranger", stranger, inSpace, false},
		{"app in Space, anonymous", anonymous, inSpace, false},
		{"app in Space, member", member, inSpace, true},
		{"app in Space, own service account", ownAccount, inSpace, true},
		{"published app, anonymous", anonymous, published, true},
		{"published app, stranger", stranger, published, true},
		{"published app, service account of another Space", foreignAccount, published, true},
		{"published but hidden app, stranger", stranger, hidden, false},
		{"published but hidden app, Space member who is no app editor", member, hidden, false},
	}
	for _, tc := range cases {
		app := tc.app
		if got := tc.viewer.canViewChart(chart, &app); got != tc.want {
			t.Errorf("%s: got %t, want %t", tc.name, got, tc.want)
		}
	}
	// Reading a published chart never makes a stranger its manager.
	if registryChartManager(stranger, chart.RegistryOwnerID, chart.RegistrySpaceID) || registryChartManager(foreignAccount, chart.RegistryOwnerID, chart.RegistrySpaceID) {
		t.Error("published Space charts must stay managed by their Space")
	}
}
