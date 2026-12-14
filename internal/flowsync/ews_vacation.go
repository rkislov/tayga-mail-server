package flowsync

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tayga/tms/internal/storage"
)

const getUserOofSettings = "GetUserOofSettings"
const setUserOofSettings = "SetUserOofSettings"

func isEWSVacationOperation(op string) bool {
	return op == getUserOofSettings+"Request" || op == setUserOofSettings+"Request"
}

func (h *ewsHandler) vacationEWS(ctx context.Context, user *storage.User, op string, req *protocolNode) (string, error) {
	address := strings.TrimSpace(req.child("Mailbox").value("Address"))
	if address == "" {
		return ewsVacationResponse(op, "ErrorInvalidRequest", "Mailbox address is required", ""), nil
	}
	if !strings.EqualFold(address, user.Email) {
		return ewsVacationResponse(op, "ErrorAccessDenied", "Automatic replies belong to the mailbox owner", ""), nil
	}
	settings, err := h.store.GetVacation(ctx, user.ID)
	if err != nil {
		return "", err
	}
	if op == getUserOofSettings+"Request" {
		return ewsVacationResponse(op, "NoError", "", ewsVacationSettings(settings)), nil
	}

	wire := req.child("UserOofSettings")
	if wire == nil || strings.TrimSpace(wire.value("OofState")) == "" {
		return ewsVacationResponse(op, "ErrorInvalidRequest", "Automatic reply state is required", ""), nil
	}
	settings.State = strings.TrimSpace(wire.value("OofState"))
	if audience := wire.child("ExternalAudience"); audience != nil {
		settings.ExternalAudience = strings.TrimSpace(audience.Text)
	}
	if duration := wire.child("Duration"); duration != nil {
		settings.Start = ewsVacationTime(duration.value("StartTime"))
		settings.End = ewsVacationTime(duration.value("EndTime"))
		if settings.Start.IsZero() || settings.End.IsZero() || !settings.Start.Before(settings.End) {
			return ewsVacationResponse(op, "ErrorInvalidScheduledOofDuration", "Invalid automatic reply period", ""), nil
		}
	} else if settings.State == storage.VacationScheduled {
		return ewsVacationResponse(op, "ErrorInvalidScheduledOofDuration", "Scheduled automatic replies require a period", ""), nil
	}
	if message := wire.child("InternalReply"); message != nil {
		settings.InternalReply = message.value("Message")
	}
	if message := wire.child("ExternalReply"); message != nil {
		settings.ExternalReply = message.value("Message")
	}
	if err = h.store.SaveVacation(ctx, user.ID, settings); errors.Is(err, storage.ErrInvalidVacation) {
		return ewsVacationResponse(op, "ErrorInvalidRequest", "Invalid automatic reply settings", ""), nil
	}
	if err != nil {
		return "", err
	}
	return ewsVacationResponse(op, "NoError", "", ""), nil
}

func ewsVacationTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if instant, err := time.Parse(time.RFC3339Nano, value); err == nil {
		return instant.UTC()
	}
	// EWS also sends unqualified UTC times, including in its published examples.
	instant, _ := time.Parse("2006-01-02T15:04:05", value)
	return instant
}

func ewsVacationSettings(settings storage.VacationSettings) string {
	var result strings.Builder
	fmt.Fprintf(&result, "<t:OofSettings><t:OofState>%s</t:OofState><t:ExternalAudience>%s</t:ExternalAudience>",
		settings.State, settings.ExternalAudience)
	if !settings.Start.IsZero() && !settings.End.IsZero() {
		fmt.Fprintf(&result, "<t:Duration><t:StartTime>%s</t:StartTime><t:EndTime>%s</t:EndTime></t:Duration>",
			settings.Start.UTC().Format(time.RFC3339Nano), settings.End.UTC().Format(time.RFC3339Nano))
	}
	fmt.Fprintf(&result, "<t:InternalReply><t:Message>%s</t:Message></t:InternalReply><t:ExternalReply><t:Message>%s</t:Message></t:ExternalReply></t:OofSettings><m:AllowExternalOof>All</m:AllowExternalOof>",
		xmlEscape(settings.InternalReply), xmlEscape(settings.ExternalReply))
	return result.String()
}

func ewsVacationResponse(op, code, message, payload string) string {
	name := strings.TrimSuffix(op, "Request") + "Response"
	class := "Success"
	if code != "NoError" {
		class = "Error"
	}
	if message != "" {
		message = "<m:MessageText>" + xmlEscape(message) + "</m:MessageText>"
	}
	return fmt.Sprintf(`<m:%s%s><m:ResponseMessage ResponseClass="%s">%s<m:ResponseCode>%s</m:ResponseCode></m:ResponseMessage>%s</m:%s>`,
		name, ewsNamespaces, class, message, code, payload, name)
}
