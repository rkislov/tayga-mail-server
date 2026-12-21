package dav

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/storage"
)

type calBackend struct {
	store storage.Driver
}

func (b *calBackend) CurrentUserPrincipal(ctx context.Context) (string, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return "", webdav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("unauthorized"))
	}
	return calPrincipal(u.Email), nil
}

func (b *calBackend) CalendarHomeSetPath(ctx context.Context) (string, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return "", webdav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("unauthorized"))
	}
	return calHome(u.Email), nil
}

func (b *calBackend) CreateCalendar(ctx context.Context, calendar *caldav.Calendar) error {
	u, ok := userFrom(ctx)
	if !ok {
		return webdav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("unauthorized"))
	}
	email, name, href, okParse := parseCalPath(calendar.Path)
	if !okParse || href != "" || name == "" {
		return webdav.NewHTTPError(http.StatusForbidden, fmt.Errorf("invalid calendar path"))
	}
	if !strings.EqualFold(email, u.Email) {
		return webdav.NewHTTPError(http.StatusForbidden, fmt.Errorf("forbidden"))
	}
	display := calendar.Name
	if display == "" {
		display = name
	}
	_, err := b.store.CreateCalendar(ctx, &storage.Calendar{
		UserID:      u.ID,
		Name:        name,
		DisplayName: display,
		Description: calendar.Description,
	})
	if err != nil {
		return webdav.NewHTTPError(http.StatusConflict, err)
	}
	return nil
}

func (b *calBackend) ListCalendars(ctx context.Context) ([]caldav.Calendar, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return nil, webdav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("unauthorized"))
	}
	rows, err := b.store.ListCalendars(ctx, u.ID)
	if err != nil {
		return nil, err
	}
	out := make([]caldav.Calendar, 0, len(rows))
	for _, c := range rows {
		out = append(out, toCalDAVCalendar(u.Email, c))
	}
	return out, nil
}

func (b *calBackend) GetCalendar(ctx context.Context, p string) (*caldav.Calendar, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return nil, webdav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("unauthorized"))
	}
	email, name, href, okParse := parseCalPath(p)
	if !okParse || name == "" || href != "" {
		return nil, webdav.NewHTTPError(http.StatusNotFound, fmt.Errorf("not found"))
	}
	if !strings.EqualFold(email, u.Email) {
		return nil, webdav.NewHTTPError(http.StatusForbidden, fmt.Errorf("forbidden"))
	}
	c, err := b.store.GetCalendarByName(ctx, u.ID, name)
	if err != nil {
		return nil, webdav.NewHTTPError(http.StatusNotFound, err)
	}
	cal := toCalDAVCalendar(u.Email, c)
	return &cal, nil
}

func (b *calBackend) GetCalendarObject(ctx context.Context, p string, _ *caldav.CalendarCompRequest) (*caldav.CalendarObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return nil, webdav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("unauthorized"))
	}
	email, calName, href, okParse := parseCalPath(p)
	if !okParse || calName == "" || href == "" {
		return nil, webdav.NewHTTPError(http.StatusNotFound, fmt.Errorf("not found"))
	}
	if !strings.EqualFold(email, u.Email) {
		return nil, webdav.NewHTTPError(http.StatusForbidden, fmt.Errorf("forbidden"))
	}
	cal, err := b.store.GetCalendarByName(ctx, u.ID, calName)
	if err != nil {
		return nil, webdav.NewHTTPError(http.StatusNotFound, err)
	}
	obj, err := b.store.GetCalendarObject(ctx, cal.ID, href)
	if err != nil {
		return nil, webdav.NewHTTPError(http.StatusNotFound, err)
	}
	recordScheduleMetadata(ctx, p, obj)
	return toCalDAVObject(u.Email, calName, obj)
}

func (b *calBackend) ListCalendarObjects(ctx context.Context, p string, _ *caldav.CalendarCompRequest) ([]caldav.CalendarObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return nil, webdav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("unauthorized"))
	}
	email, calName, href, okParse := parseCalPath(p)
	if !okParse || calName == "" || href != "" {
		return nil, webdav.NewHTTPError(http.StatusNotFound, fmt.Errorf("not found"))
	}
	if !strings.EqualFold(email, u.Email) {
		return nil, webdav.NewHTTPError(http.StatusForbidden, fmt.Errorf("forbidden"))
	}
	cal, err := b.store.GetCalendarByName(ctx, u.ID, calName)
	if err != nil {
		return nil, webdav.NewHTTPError(http.StatusNotFound, err)
	}
	rows, err := b.store.ListCalendarObjects(ctx, cal.ID)
	if err != nil {
		return nil, err
	}
	out := make([]caldav.CalendarObject, 0, len(rows))
	for _, row := range rows {
		recordScheduleMetadata(ctx, calObjectPath(u.Email, calName, row.HrefName), row)
		co, err := toCalDAVObject(u.Email, calName, row)
		if err != nil {
			return nil, err
		}
		out = append(out, *co)
	}
	return out, nil
}

func (b *calBackend) QueryCalendarObjects(ctx context.Context, p string, query *caldav.CalendarQuery) ([]caldav.CalendarObject, error) {
	objs, err := b.ListCalendarObjects(ctx, p, nil)
	if err != nil {
		return nil, err
	}
	return caldav.Filter(query, objs)
}

func (b *calBackend) PutCalendarObject(ctx context.Context, p string, cal *ical.Calendar, opts *caldav.PutCalendarObjectOptions) (*caldav.CalendarObject, error) {
	u, ok := userFrom(ctx)
	if !ok {
		return nil, webdav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("unauthorized"))
	}
	email, calName, href, okParse := parseCalPath(p)
	if !okParse || calName == "" {
		return nil, webdav.NewHTTPError(http.StatusForbidden, fmt.Errorf("invalid path"))
	}
	if !strings.EqualFold(email, u.Email) {
		return nil, webdav.NewHTTPError(http.StatusForbidden, fmt.Errorf("forbidden"))
	}
	if href == "" {
		href = storage.NewID() + ".ics"
	}
	compType, uid, err := caldav.ValidateCalendarObject(cal)
	if err != nil {
		return nil, webdav.NewHTTPError(http.StatusBadRequest, err)
	}
	if uid == "" {
		uid = storage.NewID()
	}

	dbCal, err := b.store.GetCalendarByName(ctx, u.ID, calName)
	if err != nil {
		return nil, webdav.NewHTTPError(http.StatusNotFound, err)
	}
	existing, err := b.store.GetCalendarObject(ctx, dbCal.ID, href)
	if err != nil && err != storage.ErrNotFound {
		return nil, err
	}
	if err == storage.ErrNotFound {
		existing = nil
	}
	if err := checkCalConditions(opts, existing); err != nil {
		return nil, err
	}

	var buf bytes.Buffer
	var normalized bool
	if compType == "VEVENT" {
		if normalized, err = calutil.NormalizeSchedulingCalendar(cal); err != nil {
			return nil, webdav.NewHTTPError(http.StatusBadRequest, err)
		}
	}
	if err := ical.NewEncoder(&buf).Encode(cal); err != nil {
		return nil, webdav.NewHTTPError(http.StatusBadRequest, err)
	}
	dtStart, dtEnd := extractEventTimes(cal)
	if compType == "VEVENT" {
		parsed, err := calutil.ParseICS(buf.String())
		if err != nil {
			return nil, webdav.NewHTTPError(http.StatusBadRequest, err)
		}
		dtStart, dtEnd = parsed.Start, parsed.End
	}
	obj := &storage.CalendarObject{
		CalendarID: dbCal.ID,
		UID:        uid,
		HrefName:   href,
		Data:       buf.String(),
		Component:  compType,
		DTStart:    dtStart,
		DTEnd:      dtEnd,
		CreateOnly: existing == nil,
	}
	if existing != nil {
		obj.ExpectedETag = existing.ETag
	}
	obj.ExpectedScheduleTag, _ = ctx.Value(calScheduleMatchKey{}).(string)
	obj.StrictETag = opts != nil && opts.IfMatch.IsSet() && !opts.IfMatch.IsWildcard()
	saved, err := b.store.SaveCalendarClientObject(ctx, u.ID, obj)
	if err != nil {
		return nil, calendarWriteError(err)
	}
	recordScheduleMetadata(ctx, p, saved)
	result, err := toCalDAVObject(u.Email, calName, saved)
	if err == nil && (normalized || saved.Data != buf.String()) {
		// RFC 4791 §5.3.4: the client must GET server-modified data before
		// using its validator for another conditional write.
		result.ETag = ""
		result.ModTime = time.Time{}
	}
	return result, err
}

func (b *calBackend) DeleteCalendarObject(ctx context.Context, p string) error {
	u, ok := userFrom(ctx)
	if !ok {
		return webdav.NewHTTPError(http.StatusUnauthorized, fmt.Errorf("unauthorized"))
	}
	email, calName, href, okParse := parseCalPath(p)
	if !okParse || calName == "" || href == "" {
		return webdav.NewHTTPError(http.StatusNotFound, fmt.Errorf("not found"))
	}
	if !strings.EqualFold(email, u.Email) {
		return webdav.NewHTTPError(http.StatusForbidden, fmt.Errorf("forbidden"))
	}
	cal, err := b.store.GetCalendarByName(ctx, u.ID, calName)
	if err != nil {
		return webdav.NewHTTPError(http.StatusNotFound, err)
	}
	obj, err := b.store.GetCalendarObject(ctx, cal.ID, href)
	if err != nil {
		return calendarWriteError(err)
	}
	obj.ExpectedScheduleTag, _ = ctx.Value(calScheduleMatchKey{}).(string)
	if opts, ok := ctx.Value(calConditionsKey{}).(*caldav.PutCalendarObjectOptions); ok {
		obj.ExpectedETag = obj.ETag
		obj.StrictETag = opts.IfMatch.IsSet() && !opts.IfMatch.IsWildcard()
		if err := checkCalConditions(opts, obj); err != nil {
			return err
		}
	}
	if err := b.store.DeleteCalendarMeeting(ctx, u.ID, obj); err != nil {
		return calendarWriteError(err)
	}
	return nil
}

type calConditionsKey struct{}

// The library forwards PUT validators, but its DELETE backend has no options.
func calendarRequestConditions(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			opts := &caldav.PutCalendarObjectOptions{
				IfMatch:     webdav.ConditionalMatch(r.Header.Get("If-Match")),
				IfNoneMatch: webdav.ConditionalMatch(r.Header.Get("If-None-Match")),
			}
			r = r.WithContext(context.WithValue(r.Context(), calConditionsKey{}, opts))
		}
		next.ServeHTTP(w, r)
	})
}

func calendarWriteError(err error) error {
	var booking *storage.CalendarBookingError
	switch {
	case errors.Is(err, storage.ErrNotFound):
		return webdav.NewHTTPError(http.StatusNotFound, err)
	case errors.Is(err, storage.ErrUnauthorized):
		return webdav.NewHTTPError(http.StatusForbidden, err)
	case errors.Is(err, storage.ErrCalendarConflict):
		return webdav.NewHTTPError(http.StatusPreconditionFailed, err)
	case errors.As(err, &booking):
		return webdav.NewHTTPError(http.StatusConflict, err)
	default:
		return err
	}
}

func toCalDAVCalendar(email string, c *storage.Calendar) caldav.Calendar {
	return caldav.Calendar{
		Path:                  calCollection(email, c.Name),
		Name:                  c.DisplayName,
		Description:           c.Description,
		SupportedComponentSet: []string{"VEVENT", "VTODO", "VJOURNAL"},
	}
}

func toCalDAVObject(email, calName string, o *storage.CalendarObject) (*caldav.CalendarObject, error) {
	cal, err := ical.NewDecoder(strings.NewReader(o.Data)).Decode()
	if err != nil {
		return nil, err
	}
	return &caldav.CalendarObject{
		Path:          calObjectPath(email, calName, o.HrefName),
		ModTime:       o.UpdatedAt,
		ContentLength: o.Size,
		ETag:          o.ETag,
		Data:          cal,
	}, nil
}

func checkCalConditions(opts *caldav.PutCalendarObjectOptions, existing *storage.CalendarObject) error {
	if opts == nil {
		return nil
	}
	if opts.IfNoneMatch.IsSet() {
		if opts.IfNoneMatch.IsWildcard() && existing != nil {
			return webdav.NewHTTPError(http.StatusPreconditionFailed, fmt.Errorf("resource exists"))
		}
	}
	if opts.IfMatch.IsSet() {
		if existing == nil {
			return webdav.NewHTTPError(http.StatusPreconditionFailed, fmt.Errorf("resource missing"))
		}
		ok, err := opts.IfMatch.MatchETag(existing.ETag)
		if err != nil || !ok {
			return webdav.NewHTTPError(http.StatusPreconditionFailed, fmt.Errorf("etag mismatch"))
		}
	}
	return nil
}

func extractEventTimes(cal *ical.Calendar) (start, end *time.Time) {
	for _, comp := range cal.Children {
		if comp.Name != ical.CompEvent && comp.Name != ical.CompToDo {
			continue
		}
		if prop := comp.Props.Get(ical.PropDateTimeStart); prop != nil {
			if t, err := prop.DateTime(time.UTC); err == nil {
				start = &t
			}
		}
		if prop := comp.Props.Get(ical.PropDateTimeEnd); prop != nil {
			if t, err := prop.DateTime(time.UTC); err == nil {
				end = &t
			}
		} else if prop := comp.Props.Get(ical.PropDuration); prop != nil && start != nil {
			if d, err := prop.Duration(); err == nil {
				t := start.Add(d)
				end = &t
			}
		}
		return start, end
	}
	return nil, nil
}
