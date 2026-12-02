package sipserver

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/emiago/sipgo/sip"
	"github.com/tayga/tms/internal/storage"
)

const defaultTimeServiceCode = "*100"
const defaultTimeServiceZone = "Europe/Moscow"

type TimeServiceSettings struct {
	Enabled  bool   `json:"enabled"`
	Code     string `json:"code"`
	TimeZone string `json:"time_zone"`
}

type ServiceCodeSettings struct {
	Revision int64               `json:"revision"`
	Time     TimeServiceSettings `json:"time"`
	Queue    []QueueServiceCode  `json:"queue"`
}

type timeService struct {
	TimeServiceSettings
	location *time.Location
}

var timeServiceCode = regexp.MustCompile(`^\*[0-9]{2,8}$`)

func compileTimeService(settings *TimeServiceSettings) (timeService, error) {
	effective := TimeServiceSettings{Enabled: true, Code: defaultTimeServiceCode, TimeZone: defaultTimeServiceZone}
	if settings != nil {
		effective = *settings
	}
	if _, _, reserved := matchQueueServiceCode(effective.Code); !timeServiceCode.MatchString(effective.Code) || reserved {
		return timeService{}, fmt.Errorf("time service requires a star followed by two to eight digits outside the queue code prefixes")
	}
	if effective.TimeZone == "" || effective.TimeZone == "Local" || len(effective.TimeZone) > 128 {
		return timeService{}, fmt.Errorf("choose an IANA time zone for the time service")
	}
	location, err := time.LoadLocation(effective.TimeZone)
	if err != nil {
		return timeService{}, fmt.Errorf("invalid IANA time zone %q", effective.TimeZone)
	}
	return timeService{TimeServiceSettings: effective, location: location}, nil
}

func (s *Server) serviceCodeView(revision int64, clock timeService) ServiceCodeSettings {
	settings := clock.TimeServiceSettings
	settings.Enabled = settings.Enabled && s.addr.Addr().Is4()
	return ServiceCodeSettings{Revision: revision, Time: settings, Queue: slices.Clone(queueServiceCodes)}
}

func (s *Server) GetServiceCodes(ctx context.Context, tenantID string) (ServiceCodeSettings, error) {
	plan, err := s.GetRouting(ctx, tenantID)
	if err != nil {
		return ServiceCodeSettings{}, err
	}
	clock, err := compileTimeService(plan.Voice.TimeService)
	return s.serviceCodeView(plan.Revision, clock), err
}

func (s *Server) PutServiceCodes(ctx context.Context, tenantID string, revision int64, settings TimeServiceSettings) (ServiceCodeSettings, error) {
	clock, err := compileTimeService(&settings)
	if err != nil {
		return ServiceCodeSettings{}, fmt.Errorf("%w: %v", ErrSIPRoutingInvalid, err)
	}
	row, err := s.changeRouting(ctx, routingScope{tenantID: tenantID}, revision, func(row storage.SIPRoutingRecord) (routingDocument, error) {
		doc, err := s.document(row)
		doc.Voice.TimeService = &settings
		return doc, err
	})
	if err != nil {
		return ServiceCodeSettings{}, err
	}
	return s.serviceCodeView(row.Revision, clock), nil
}

func (s *Server) UserServiceCodes(tenantID string) ServiceCodeSettings {
	voice := s.routing.active.Load().voice[tenantID]
	if voice == nil {
		return s.serviceCodeView(0, timeService{})
	}
	return s.serviceCodeView(0, voice.timeService)
}

type clockClips map[string][]byte

func loadClockClips() (map[string]clockClips, error) {
	packs := make(map[string]clockClips)
	for _, language := range notificationLanguages {
		for _, voice := range notificationVoices {
			path := "voice_prompts/" + language + "/" + voice + "/clock"
			raw, err := stockVoiceFS.ReadFile(path + ".json")
			if err != nil {
				return nil, err
			}
			samples, err := stockVoiceFS.ReadFile(path + ".pcm")
			if err != nil {
				return nil, err
			}
			var offsets map[string][2]int
			if err := json.Unmarshal(raw, &offsets); err != nil {
				return nil, err
			}
			clips := make(clockClips, len(offsets))
			for word, span := range offsets {
				start, end := span[0], span[1]
				if start < 0 || end <= start || end > len(samples) || start%2 != 0 || end%2 != 0 {
					return nil, fmt.Errorf("invalid time service recording %s: %s", path, word)
				}
				clips[word] = samples[start:end]
			}
			packs[language+"/"+voice] = clips
		}
	}
	return packs, nil
}

var clockPacks = sync.OnceValues(loadClockClips)

func clockNumber(words []string, number int, feminine bool) []string {
	if number > 20 {
		words = append(words, strconv.Itoa(number/10*10))
		number %= 10
		if number == 0 {
			return words
		}
	}
	switch {
	case feminine && number == 1:
		return append(words, "one_f")
	case feminine && number == 2:
		return append(words, "two_f")
	default:
		return append(words, strconv.Itoa(number))
	}
}

func clockUnit(unit string, number int, russian bool) string {
	switch {
	case !russian && number == 1:
		return unit + "_one"
	case russian && (number < 11 || number > 14):
		switch number % 10 {
		case 1:
			return unit + "_one"
		case 2, 3, 4:
			return unit + "_few"
		}
	}
	return unit + "_many"
}

func clockWords(language string, now time.Time) []string {
	hour, minute := now.Hour(), now.Minute()
	russian := language == "ru"
	words := clockNumber([]string{"intro"}, hour, false)
	words = append(words, clockUnit("hour", hour, russian))
	if !russian {
		words = append(words, "and")
	}
	words = clockNumber(words, minute, russian)
	return append(words, clockUnit("minute", minute, russian))
}

func clockAnnouncement(language, voice string, now time.Time) ([]byte, error) {
	packs, err := clockPacks()
	if err != nil {
		return nil, err
	}
	clips := packs[language+"/"+voice]
	var audio []byte
	for _, word := range clockWords(language, now) {
		clip := clips[word]
		if len(clip) == 0 {
			return nil, fmt.Errorf("missing time service recording %s/%s/%s", language, voice, word)
		}
		audio = append(audio, clip...)
	}
	return audio, nil
}

func (s *Server) serveTimeService(req *sip.Request, tx sip.ServerTransaction, voice *tenantVoice, caller *storage.SIPExtension) bool {
	number := req.Recipient.User
	if voice == nil || !voice.timeService.Enabled || voice.timeService.Code != number || !s.addr.Addr().Is4() {
		return false
	}
	traceRoute(tx, "time_service", number, "")
	if !s.reserve(caller.UserID, "") {
		respond(req, tx, 486, "Busy Here")
		return true
	}
	defer s.releaseUser(caller.UserID)
	now := time.Now()
	pack := voice.notificationConfig.effective()
	audio, err := clockAnnouncement(pack.Language, pack.Voice, now.In(voice.timeService.location))
	if err != nil {
		s.log.Error("cannot prepare SIP time announcement", "error", err)
		respond(req, tx, 503, "Voice Service Unavailable")
		return true
	}
	session, err := s.voiceAnswer(req, tx, nil, nil, nil)
	if err != nil {
		respond(req, tx, 488, "G.711 Voice Service Unavailable")
		return true
	}
	defer session.relay.close()
	defer session.finish()
	session.play(session.ctx, audio)
	return true
}
