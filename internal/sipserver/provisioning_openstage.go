package sipserver

import (
	"context"
	"encoding/hex"
	"encoding/xml"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/tayga/tms/internal/config"
	"github.com/tayga/tms/internal/storage"
)

type openStageProvisioning struct {
	networks   []netip.Prefix
	devices    map[netip.Addr]config.SIPProvisioningDevice
	host, port string
}

type dlsItem struct {
	Name  string `xml:"name,attr"`
	Value string `xml:",chardata"`
}

type dlsRequest struct {
	XMLName xml.Name `xml:"http://www.siemens.com/DLS WorkpointMessage"`
	Message struct {
		Nonce  string    `xml:"nonce,attr"`
		Reason string    `xml:"ReasonForContact"`
		Items  []dlsItem `xml:"ItemList>Item"`
	} `xml:"Message"`
}

type dlsResponse struct {
	XMLName xml.Name `xml:"http://www.siemens.com/DLS DLSMessage"`
	Message struct {
		Nonce  string    `xml:"nonce,attr"`
		Action string    `xml:"Action"`
		Items  []dlsItem `xml:"ItemList>Item,omitempty"`
	} `xml:"Message"`
}

// ServeOpenStageProvisioning handles phone-initiated DLS provisioning over HTTPS.
func (s *Server) ServeOpenStageProvisioning(w http.ResponseWriter, r *http.Request) {
	if s == nil || s.provisioning == nil || r.TLS == nil {
		http.NotFound(w, r)
		return
	}
	dls := &s.provisioning.dls
	remote, err := netip.ParseAddrPort(r.RemoteAddr)
	ip := remote.Addr().Unmap()
	device, found := dls.devices[ip]
	assigned := s.routing.active.Load().provisioning.dls[ip]
	if err != nil || (assigned == nil && (!found || !allowedProvisioningIP(dls.networks, ip))) {
		http.NotFound(w, r)
		return
	}
	if assigned != nil {
		device = assigned.config
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var request dlsRequest
	reader := http.MaxBytesReader(w, r.Body, 65536)
	if err := xml.NewDecoder(reader).Decode(&request); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	message := request.Message
	if message.Nonce == "" || len(message.Nonce) > 128 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var response dlsResponse
	var owner *storage.User
	response.Message.Nonce = message.Nonce
	response.Message.Action = "CleanUp"
	switch strings.TrimSpace(message.Reason) {
	case "start-up", "solicited":
		if !dlsMatchesMAC(message.Items, device.MAC) {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		var user *storage.User
		var values profileValues
		var err error
		if assigned != nil {
			user, values, err = s.provisionAssignedValues(ctx, assigned)
		} else {
			user, values, err = s.provisionValues(ctx, device, dls.host, dls.port)
		}
		cancel()
		if err != nil {
			http.NotFound(w, r)
			return
		}
		owner = user
		response.Message.Action = "WriteItems"
		response.Message.Items = openStageSettings(values)
	case "clean-up", "reply-to", "local-changes":
	default:
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	data, err := xml.Marshal(response)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	w.Header().Set("Content-Length", strconv.Itoa(len(xml.Header)+len(data)))
	if _, err := w.Write(append([]byte(xml.Header), data...)); err == nil && owner != nil {
		s.diagnostics.profileDelivered(owner, device.MAC, device.Profile)
	}
}

func dlsMatchesMAC(items []dlsItem, mac string) bool {
	for _, item := range items {
		if item.Name == "mac-addr" {
			address, err := net.ParseMAC(strings.TrimSpace(item.Value))
			return err == nil && hex.EncodeToString(address) == mac
		}
	}
	return false
}

func openStageSettings(values profileValues) []dlsItem {
	transport := "0"
	if values.Secure {
		transport = "2"
	}
	items := []dlsItem{
		{"e164", values.Extension}, {"sip-name", values.Name}, {"register-by-name", "false"},
		{"reg-addr", values.Host}, {"reg-port", values.Port},
		{"registrar-addr", values.Host}, {"registrar-port", values.Port},
		{"server-type", "0"}, {"realm", realm}, {"sip-user-id", values.User}, {"sip-pwd", values.Password},
		{"sip-transport-user", transport}, {"voip-payload-security-allowed", strconv.FormatBool(values.Secure)},
	}
	if values.Secure {
		items = append(items, dlsItem{"voip-server-validation", "true"}, dlsItem{"srtp-key-negotiation-method", "1"})
	}
	return items
}
