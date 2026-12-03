package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestDeploymentStatusAndMetrics(t *testing.T) {
	f := newFileFixture(t)
	f.s.cfg.HTTP.Admins = []string{"owner@example.com"}
	response := f.call(0, "GET", "/api/v1/admin/status", "", 200)
	var data struct {
		Deployment *struct {
			Mode      string
			Total, Up int
			Nodes     []any
		}
	}
	if e := json.Unmarshal(response.Body.Bytes(), &data); e != nil || data.Deployment == nil || data.Deployment.Mode != "standalone" || data.Deployment.Total != 1 || len(data.Deployment.Nodes) != 1 {
		t.Fatal(response.Body.String(), e)
	}
	if e := f.s.store.UpdateUserRoles(t.Context(), f.users[1], "tenant_admin"); e != nil {
		t.Fatal(e)
	}
	response = f.call(1, "GET", "/api/v1/admin/status", "", 200)
	if e := json.Unmarshal(response.Body.Bytes(), &data); e != nil || data.Deployment != nil {
		t.Fatal("infrastructure exposed to tenant administrator", response.Body.String(), e)
	}
	response = f.call(-1, "GET", "/metrics", "", 200)
	if !strings.Contains(response.Body.String(), `tayga_deployment_info{mode="standalone"} 1`) || !strings.Contains(response.Body.String(), "tayga_service_state") {
		t.Fatal(response.Body.String())
	}
}
