package mattermost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/tayga/tms/internal/chat"
	"github.com/tayga/tms/internal/mmplugins"
	"github.com/tayga/tms/internal/mmsettings"
	"github.com/tayga/tms/internal/storage"
)

type productDetails struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	TeamID        string `json:"team_id"`
	BoardTeamID   string `json:"teamId"`
	DeleteAt      int64  `json:"delete_at"`
	BoardDeleteAt int64  `json:"deleteAt"`
	Members       []struct {
		UserID string   `json:"user_id"`
		Roles  []string `json:"roles"`
	} `json:"members"`
}

type productResponse struct {
	status int
	data   bytes.Buffer
}

func (p *productResponse) Header() http.Header { return make(http.Header) }
func (p *productResponse) WriteHeader(status int) {
	if p.status == 0 {
		p.status = status
	}
}
func (p *productResponse) Write(data []byte) (int, error) {
	p.WriteHeader(200)
	if len(data) > 4<<20-p.data.Len() {
		return 0, errors.New("product response too large")
	}
	return p.data.Write(data)
}

func queryProduct(rt *mmplugins.Runtime, r *http.Request, userID, path string, result any) bool {
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, path, nil)
	if err != nil {
		return false
	}
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	response := &productResponse{}
	rt.ServeHTTP(response, req, userID)
	return response.status == http.StatusOK && json.Unmarshal(response.data.Bytes(), result) == nil
}

func productForUser(rt *mmplugins.Runtime, r *http.Request, u *storage.User, p storage.SpaceProduct, manage bool) (productDetails, bool) {
	var item productDetails
	base := "/plugins/focalboard/api/v2/boards/"
	if p.Kind == "playbooks" {
		base = "/plugins/playbooks/api/v0/playbooks/"
	}
	uid, team := chat.ID(u.ID), chat.ID(u.TenantID)
	if !queryProduct(rt, r, uid, base+p.ItemID, &item) || item.ID != p.ItemID || item.DeleteAt != 0 || item.BoardDeleteAt != 0 {
		return item, false
	}
	if p.Kind == "playbooks" && item.TeamID != team || p.Kind == "boards" && item.BoardTeamID != team {
		return item, false
	}
	if !manage {
		return item, true
	}
	if p.Kind == "playbooks" {
		for _, member := range item.Members {
			if member.UserID == uid && slices.Contains(member.Roles, "playbook_admin") {
				return item, true
			}
		}
		return item, false
	}
	var members []struct {
		UserID      string `json:"userId"`
		SchemeAdmin bool   `json:"schemeAdmin"`
	}
	if !queryProduct(rt, r, uid, base+p.ItemID+"/members", &members) {
		return item, false
	}
	for _, member := range members {
		if member.UserID == uid && member.SchemeAdmin {
			return item, true
		}
	}
	return item, false
}

func (s *API) spaceProducts(w http.ResponseWriter, r *http.Request, u *storage.User) {
	if u.AuthSource == "bot" || u.AuthSource == "federated" {
		s.failure(w, chat.ErrForbidden)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		wrongMethod(w)
		return
	}
	rt, err := s.pluginRuntimeForScope(r.Context(), userScope(u))
	if err != nil {
		fail(w, 503, "tms.products.unavailable", "Boards and Playbooks are unavailable")
		return
	}
	if r.Method == http.MethodPut {
		var p storage.SpaceProduct
		if !decode(w, r, &p) {
			return
		}
		if !p.Valid() || p.SpaceID == "" && p.BoardID != "" {
			s.failure(w, chat.ErrInvalid)
			return
		}
		p.TenantID, p.DomainID = u.TenantID, u.DomainID
		if _, ok := productForUser(rt, r, u, p, true); !ok {
			s.failure(w, chat.ErrForbidden)
			return
		}
		if p.BoardID != "" {
			if _, ok := productForUser(rt, r, u, storage.SpaceProduct{Kind: "boards", ItemID: p.BoardID}, false); !ok {
				s.failure(w, chat.ErrForbidden)
				return
			}
		}
		if err = s.store.SetSpaceProduct(r.Context(), u.ID, p); err != nil {
			switch {
			case errors.Is(err, storage.ErrFileSpaceForbidden):
				s.failure(w, chat.ErrForbidden)
			case errors.Is(err, storage.ErrFileSpaceInvalid):
				s.failure(w, chat.ErrInvalid)
			case errors.Is(err, storage.ErrFileSpaceConflict):
				fail(w, 409, "tms.space.product_conflict", "Move the board’s playbooks to the space or another board first")
			default:
				s.failure(w, err)
			}
			return
		}
		write(w, 200, p)
		return
	}
	id := r.URL.Query().Get("space_id")
	if !storage.ValidFileSpaceID(id) {
		s.failure(w, chat.ErrInvalid)
		return
	}
	space, err := s.store.GetFileSpace(r.Context(), id)
	if err != nil {
		s.failure(w, err)
		return
	}
	rights, err := s.store.FileSpaceRights(r.Context(), id, u.ID)
	if err != nil {
		s.failure(w, err)
		return
	}
	if space.TenantID != u.TenantID || rights == "" {
		s.failure(w, chat.ErrForbidden)
		return
	}
	links, err := s.store.ListSpaceProducts(r.Context(), id, u.TenantID, u.DomainID)
	if err != nil {
		s.failure(w, err)
		return
	}
	type linkedItem struct {
		storage.SpaceProduct
		Title string `json:"title"`
		Route string `json:"route"`
	}
	out := []linkedItem{}
	visibleBoards := map[string]bool{}
	for _, p := range links {
		if p.BoardID != "" && !visibleBoards[p.BoardID] {
			continue
		}
		item, ok := productForUser(rt, r, u, p, false)
		if !ok {
			continue
		}
		route := "/playbooks/" + p.ItemID + "/outline"
		if p.Kind == "boards" {
			visibleBoards[p.ItemID] = true
			route = "/team/" + item.BoardTeamID + "/" + p.ItemID
		}
		out = append(out, linkedItem{p, item.Title, route})
	}
	write(w, 200, out)
}

type pluginStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *pluginStatusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *pluginStatusWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(data)
}

func (s *API) serveSpaceProductPlugin(w http.ResponseWriter, r *http.Request, rt *mmplugins.Runtime, uid string, scope mmsettings.Scope) {
	if r.Method != http.MethodDelete || uid == "" {
		rt.ServeHTTP(w, r, uid)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/plugins/"), "/")
	p := storage.SpaceProduct{TenantID: scope.TenantID, DomainID: scope.DomainID}
	if len(parts) == 5 && parts[1] == "api" {
		p.ItemID = parts[4]
		if parts[0] == "focalboard" && parts[2] == "v2" && parts[3] == "boards" {
			p.Kind = "boards"
		}
		if parts[0] == "playbooks" && parts[2] == "v0" && parts[3] == "playbooks" {
			p.Kind = "playbooks"
		}
	}
	if !p.Valid() {
		rt.ServeHTTP(w, r, uid)
		return
	}
	response := &pluginStatusWriter{ResponseWriter: w}
	rt.ServeHTTP(response, r, uid)
	if response.status >= 200 && response.status < 300 {
		if err := s.store.RemoveDeletedSpaceProduct(context.WithoutCancel(r.Context()), p); err != nil {
			s.log.Error("remove deleted space product", "kind", p.Kind, "item_id", p.ItemID, "error", err)
		}
	}
}
