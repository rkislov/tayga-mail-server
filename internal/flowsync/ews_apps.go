package flowsync

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/tayga/tms/internal/outlookchat"
	"github.com/tayga/tms/internal/storage"
)

const maxOutlookManifest = 256 << 10

var outlookAppGUID = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
var outlookVersionHint = regexp.MustCompile(`^[0-9][0-9.,; ]{0,127}$`)
var outlookAPIVersion = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}(\.[0-9]{1,5}){0,2}$`)

func outlookDiscoveryFlag(name string) bool {
	switch name {
	case "IncludeAllInstalledAddIns", "IncludeEntitlementData", "IncludeManifestData", "IncludeCustomAppsData", "IncludeGenericInfoData":
		return true
	default:
		return false
	}
}

func normalizeOutlookAppID(value string) (string, error) {
	value = strings.Trim(strings.TrimSpace(value), "{}")
	if !outlookAppGUID.MatchString(value) {
		return "", fmt.Errorf("invalid app ID")
	}
	return strings.ToLower(value), nil
}
func validateOutlookManifest(raw []byte) (string, error) {
	if len(raw) == 0 || len(raw) > maxOutlookManifest || strings.Contains(strings.ToUpper(string(raw)), "<!DOCTYPE") {
		return "", fmt.Errorf("invalid manifest size or document type")
	}
	doc, err := parseProtocolXML(raw)
	if err != nil {
		return "", err
	}
	root := doc.Children[0]
	if root.Name.Local != "OfficeApp" || (root.Name.Space != "http://schemas.microsoft.com/office/appforoffice/1.1" && root.Name.Space != "http://schemas.microsoft.com/office/appforoffice/1.0") || nodeAttr(root, "type") != "MailApp" {
		return "", fmt.Errorf("Outlook MailApp manifest required")
	}
	for _, name := range []string{"Id", "Version", "Permissions", "Hosts", "FormSettings"} {
		count := 0
		for _, c := range root.Children {
			if c.Name.Local == name {
				count++
			}
		}
		if count != 1 {
			return "", fmt.Errorf("one %s required", name)
		}
	}
	id, err := normalizeOutlookAppID(root.value("Id"))
	if err != nil {
		return "", err
	}
	version := strings.Split(strings.TrimSpace(root.value("Version")), ".")
	if len(version) != 4 {
		return "", fmt.Errorf("four-part version required")
	}
	for _, part := range version {
		if _, err := strconv.ParseUint(part, 10, 16); err != nil {
			return "", fmt.Errorf("invalid manifest version")
		}
	}
	switch strings.TrimSpace(root.value("Permissions")) {
	case "Restricted", "ReadItem", "ReadWriteItem", "ReadWriteMailbox":
	default:
		return "", fmt.Errorf("unsupported Outlook permission")
	}
	hosts := root.child("Hosts")
	if len(hosts.Children) != 1 || hosts.Children[0].Name.Local != "Host" || nodeAttr(hosts.Children[0], "Name") != "Mailbox" {
		return "", fmt.Errorf("Mailbox host required")
	}
	sources := 0
	var visit func(*protocolNode) error
	visit = func(n *protocolNode) error {
		if n.Name.Local == "SourceLocation" {
			sources++
		}
		if n.Name.Local == "SourceLocation" || n.Name.Local == "Url" || n.Name.Local == "IconUrl" || n.Name.Local == "HighResolutionIconUrl" || n.Name.Local == "SupportUrl" {
			value := nodeAttr(n, "DefaultValue")
			if value != "" {
				u, e := url.Parse(value)
				if e != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
					return fmt.Errorf("HTTPS resource URL required")
				}
			}
		}
		for _, c := range n.Children {
			if err := visit(c); err != nil {
				return err
			}
		}
		return nil
	}
	if err = visit(root); err != nil {
		return "", err
	}
	if sources == 0 {
		return "", fmt.Errorf("read-form source required")
	}
	return id, nil
}
func isOutlookAppOperation(op string) bool {
	switch op {
	case "GetAppManifests", "GetAppMarketplaceUrl", "InstallApp", "DisableApp", "UninstallApp", "GetClientAccessToken":
		return true
	}
	return false
}

func appOperationResponse(op, code, message, content string) string {
	class := "Success"
	if code != "NoError" {
		class = "Error"
	}
	messageXML := ""
	if message != "" {
		messageXML = "<m:MessageText>" + xmlEscape(message) + "</m:MessageText>"
	}
	return fmt.Sprintf(`<m:%sResponse%s ResponseClass="%s">%s<m:ResponseCode>%s</m:ResponseCode>%s</m:%sResponse>`, op, ewsNamespaces, class, messageXML, code, content, op)
}
func (h *ewsHandler) currentChatApp(ctx context.Context, u *storage.User, raw []byte) bool {
	expected := outlookchat.MailboxManifest(ctx, h.store, u, h.publicURL, h.mattermostEnabled)
	return len(expected) != 0 && bytes.Equal(raw, expected)
}

// Exchange 2013 SP1 (EWS 2.5) introduced Apps/App in place of Manifests
// even when the caller doesn't provide API or schema hints in the body.
func outlookAppsTarget(target string) bool {
	major, minor, ok := strings.Cut(strings.TrimSpace(target), ".")
	if !ok {
		return false
	}
	ma, err := strconv.ParseUint(major, 10, 16)
	mi, err2 := strconv.ParseUint(minor, 10, 16)
	return err == nil && err2 == nil && (ma > 2 || ma == 2 && mi >= 5)
}

func (h *ewsHandler) outlookAppsEWS(ctx context.Context, u *storage.User, op, body, target string) (string, error) {
	fail := func(code, message string) (string, error) {
		if op == "GetAppManifests" {
			if t := traceRequestFromContext(ctx); t != nil {
				t.AppDiscoveryError = message
			}
		}
		return appOperationResponse(op, code, message, ""), nil
	}
	doc, err := parseProtocolXML([]byte(body))
	if err != nil {
		return fail("ErrorInvalidRequest", "Invalid XML")
	}
	root := doc.find(op)
	if root == nil {
		return fail("ErrorInvalidRequest", "Missing request")
	}
	if op == "GetAppManifests" {
		if t := traceRequestFromContext(ctx); t != nil {
			for i, c := range root.Children {
				if i >= 16 {
					break
				}
				t.AppRequestFields = append(t.AppRequestFields, boundedLog(c.Name.Local))
			}
			if v := root.value("ApiVersionSupported"); outlookVersionHint.MatchString(v) {
				t.AppAPIVersion = v
			}
			if v := root.value("SchemaVersionSupported"); outlookVersionHint.MatchString(v) {
				t.AppSchemaVersion = v
			}
		}
	}
	if doc.find("ExchangeImpersonation") != nil {
		return fail("ErrorAccessDenied", "Add-ins belong to the authenticated mailbox")
	}
	// Deliberately no Mailbox/UserId/Delegate selector. Every storage key uses u.ID.
	seen := map[string]bool{}
	flags := map[string]bool{}
	for _, c := range root.Children {
		if seen[c.Name.Local] || len(c.Children) > 0 {
			return fail("ErrorInvalidRequest", "Duplicate or structured argument")
		}
		seen[c.Name.Local] = true
		allowed := false
		switch op {
		case "GetAppManifests", "GetAppMarketplaceUrl":
			allowed = c.Name.Local == "ApiVersionSupported" || c.Name.Local == "SchemaVersionSupported"
			if op == "GetAppManifests" && outlookDiscoveryFlag(c.Name.Local) {
				allowed = true
				switch strings.TrimSpace(c.Text) {
				case "true", "1":
					flags[c.Name.Local] = true
				case "false", "0":
					flags[c.Name.Local] = false
				default:
					return fail("ErrorInvalidRequest", "Invalid discovery flag")
				}
			}
		case "InstallApp":
			allowed = c.Name.Local == "Manifest"
		case "UninstallApp":
			allowed = c.Name.Local == "ID"
		case "DisableApp":
			allowed = c.Name.Local == "ID" || c.Name.Local == "DisableReason"
		}
		if !allowed {
			return fail("ErrorInvalidRequest", "Unsupported argument")
		}
	}
	switch op {
	case "GetAppManifests", "GetAppMarketplaceUrl":
		for _, name := range []string{"ApiVersionSupported", "SchemaVersionSupported"} {
			if root.child(name) != nil && !outlookAPIVersion.MatchString(root.value(name)) {
				return fail("ErrorInvalidRequest", "Invalid version")
			}
		}
		if op == "GetAppMarketplaceUrl" {
			return appOperationResponse(op, "NoError", "", `<m:AppMarketplaceUrl>https://appsource.microsoft.com/marketplace/apps?product=office%3Boutlook</m:AppMarketplaceUrl>`), nil
		}
		manifestRequested := !seen["IncludeManifestData"] || flags["IncludeManifestData"]
		trace := traceRequestFromContext(ctx)
		if trace != nil {
			trace.AppDiscoveryFlags = flags
			trace.AppManifestRequested = &manifestRequested
		}
		modern := len(flags) != 0 || seen["ApiVersionSupported"] || seen["SchemaVersionSupported"] || outlookAppsTarget(target)
		switch nodeAttr(doc.child("Envelope").child("Header").child("RequestServerVersion"), "Version") {
		case "Exchange2013_SP1", "Exchange2016":
			modern = true
		}
		// EWS AppType requires a Manifest even when metadata was requested.
		// We have no separate catalog (Apps/Metadata/CustomApps) or entitlements.
		if !manifestRequested {
			return appOperationResponse(op, "NoError", "", `<m:Apps/>`), nil
		}
		apps, err := h.store.ListOutlookApps(ctx, u.ID)
		if err != nil {
			return "", err
		}
		includeMetadata := flags["IncludeGenericInfoData"] || flags["IncludeCustomAppsData"] || flags["IncludeAllInstalledAddIns"]
		var content strings.Builder
		if modern {
			content.WriteString(`<m:Apps>`)
		} else {
			content.WriteString(`<m:Manifests>`)
		}
		for _, app := range apps {
			// An inventory request must not reactivate a disabled installation.
			if !app.Enabled {
				continue
			}
			if app.ID == outlookchat.ID {
				current := outlookchat.MailboxManifest(ctx, h.store, u, h.publicURL, h.mattermostEnabled)
				if !outlookchat.MatchesInstallation(app.Manifest, current) {
					continue
				}
				// Serve updates for opted-in users without writing during discovery.
				app.Manifest = current
				if trace != nil {
					trace.AppChatOffered = true
				}
			}
			encoded := base64.StdEncoding.EncodeToString(app.Manifest)
			if modern {
				content.WriteString(`<t:App>`)
				if includeMetadata {
					// EWS types.xsd: AppMetadata precedes Manifest. All local
					// installs are optional, private, per-mailbox add-ins. No
					// store, consent, licensing or issuer state can be inferred.
					content.WriteString(`<t:Metadata><t:ProductId>` + xmlEscape(app.ID) + `</t:ProductId>`)
					content.WriteString(`<t:EnabledStatus>` + strconv.FormatBool(app.Enabled) + `</t:EnabledStatus>`)
					content.WriteString(`<t:ExtensionType>Private</t:ExtensionType><t:IsMandatory>false</t:IsMandatory></t:Metadata>`)
				}
				content.WriteString(`<t:Manifest>` + encoded + `</t:Manifest></t:App>`)
			} else {
				content.WriteString(`<m:Manifest>` + encoded + `</m:Manifest>`)
			}
			if trace != nil {
				trace.AppManifestCount++
			}
		}
		if modern {
			content.WriteString(`</m:Apps>`)
		} else {
			content.WriteString(`</m:Manifests>`)
		}
		return appOperationResponse(op, "NoError", "", content.String()), nil
	case "InstallApp":
		encoded := strings.Join(strings.Fields(root.value("Manifest")), "")
		if len(encoded) > base64.StdEncoding.EncodedLen(maxOutlookManifest) {
			return fail("ErrorInvalidManifest", "Manifest too large")
		}
		raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
		if err != nil {
			return fail("ErrorInvalidManifest", "Invalid manifest encoding")
		}
		id, err := validateOutlookManifest(raw)
		if err != nil {
			return fail("ErrorInvalidManifest", err.Error())
		}
		if id == outlookchat.ID && !h.currentChatApp(ctx, u, raw) {
			return fail("ErrorAccessDenied", "Tayga Chat is unavailable or its manifest has changed")
		}
		err = h.store.InstallOutlookApp(ctx, u.ID, id, raw)
		if errors.Is(err, storage.ErrOutlookAppExists) {
			return fail("ErrorExtensionAlreadyInstalled", "App already installed")
		}
		if errors.Is(err, storage.ErrOutlookAppLimit) {
			return fail("ErrorExceededMaxAppsAllowed", "Mailbox app limit reached")
		}
		if err != nil {
			return "", err
		}
	case "DisableApp", "UninstallApp":
		id, err := normalizeOutlookAppID(root.value("ID"))
		if err != nil {
			return fail("ErrorInvalidRequest", "Invalid app ID")
		}
		if op == "DisableApp" {
			switch root.value("DisableReason") {
			case "NoReason", "OutlookClientPerformance", "OWAClientPerformance", "MobileClientPerformance":
			default:
				return fail("ErrorInvalidRequest", "Invalid disable reason")
			}
			err = h.store.DisableOutlookApp(ctx, u.ID, id)
		} else {
			err = h.store.UninstallOutlookApp(ctx, u.ID, id)
		}
		if errors.Is(err, storage.ErrNotFound) {
			return fail("ErrorExtensionNotFound", "App is not installed in this mailbox")
		}
		if err != nil {
			return "", err
		}
	case "GetClientAccessToken":
		return fail("ErrorNotSupported", "Exchange callback tokens are not issued; add-ins must use their own authentication")
	default:
		return fail("ErrorInvalidRequest", "Unsupported app operation")
	}
	return appOperationResponse(op, "NoError", "", ""), nil
}
