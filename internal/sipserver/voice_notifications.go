package sipserver

import (
	"context"
	"embed"
	"fmt"
	"slices"
	"sync"

	"github.com/tayga/tms/internal/storage"
)

const (
	promptVoicemail       = "voicemail"
	promptQueueWait       = "queue_wait"
	promptQueueTimeout    = "queue_timeout"
	promptCallbackSuccess = "callback_success"
	promptCallbackFailure = "callback_failure"
	promptIVR             = "ivr_welcome"
	MaxVoicePromptBytes   = 500000
)

var promptKinds = []string{promptVoicemail, promptQueueWait, promptQueueTimeout, promptCallbackSuccess, promptCallbackFailure, promptIVR}

type voiceNotifications struct {
	Language string                       `json:"language"`
	Voice    string                       `json:"voice"`
	Custom   map[string]map[string][]byte `json:"custom,omitempty"`
}

type VoiceNotificationView struct {
	Revision int64               `json:"revision"`
	Language string              `json:"language"`
	Voice    string              `json:"voice"`
	Prompts  []string            `json:"prompts"`
	Custom   map[string][]string `json:"custom"`
}

type stockPrompt struct{ wav, pcm []byte }

//go:embed voice_prompts
var stockVoiceFS embed.FS

var stockVoicePrompts = sync.OnceValues(loadStockVoicePrompts)

func loadStockVoicePrompts() (map[string]stockPrompt, error) {
	out := make(map[string]stockPrompt)
	for _, language := range []string{"ru", "en"} {
		for _, voice := range []string{"female", "male"} {
			for _, kind := range promptKinds {
				key := language + "/" + voice + "/" + kind
				wav, err := stockVoiceFS.ReadFile("voice_prompts/" + key + ".wav")
				if err != nil {
					return nil, err
				}
				pcm, err := promptPCM(wav)
				if err != nil {
					return nil, fmt.Errorf("stock voice prompt %s: %w", key, err)
				}
				out[key] = stockPrompt{wav: wav, pcm: pcm}
			}
		}
	}
	return out, nil
}

func stockVoicePrompt(language, voice, kind string) (stockPrompt, error) {
	prompts, err := stockVoicePrompts()
	if err != nil {
		return stockPrompt{}, err
	}
	return prompts[language+"/"+voice+"/"+kind], nil
}

func (cfg *voiceNotifications) effective() voiceNotifications {
	if cfg == nil {
		return voiceNotifications{Language: "ru", Voice: "female"}
	}
	out := *cfg
	if out.Language == "" {
		out.Language = "ru"
	}
	if out.Voice == "" {
		out.Voice = "female"
	}
	return out
}

func notificationLanguageValid(language string) bool { return language == "ru" || language == "en" }
func notificationVoiceValid(voice string) bool       { return voice == "female" || voice == "male" }

func compileNotifications(cfg voiceNotifications) (map[string][]byte, error) {
	selected := make(map[string][]byte, len(promptKinds))
	if !notificationLanguageValid(cfg.Language) || !notificationVoiceValid(cfg.Voice) {
		return nil, fmt.Errorf("invalid language or voice")
	}
	for language, library := range cfg.Custom {
		if !notificationLanguageValid(language) {
			return nil, fmt.Errorf("invalid prompt language")
		}
		for kind := range library {
			if !slices.Contains(promptKinds, kind) {
				return nil, fmt.Errorf("invalid voice notification %q", kind)
			}
		}
	}
	for _, kind := range promptKinds {
		if wav := cfg.Custom[cfg.Language][kind]; wav != nil {
			pcm, err := promptPCM(wav)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", kind, err)
			}
			selected[kind] = pcm
		} else {
			stock, err := stockVoicePrompt(cfg.Language, cfg.Voice, kind)
			if err != nil {
				return nil, err
			}
			selected[kind] = stock.pcm
		}
	}
	return selected, nil
}

func notificationView(revision int64, cfg voiceNotifications) VoiceNotificationView {
	out := VoiceNotificationView{Revision: revision, Language: cfg.Language, Voice: cfg.Voice,
		Prompts: slices.Clone(promptKinds), Custom: make(map[string][]string)}
	for language, library := range cfg.Custom {
		for _, kind := range promptKinds {
			if library[kind] != nil {
				out.Custom[language] = append(out.Custom[language], kind)
			}
		}
	}
	return out
}

func (s *Server) getVoiceNotificationSettings(ctx context.Context, tenantID string) (int64, voiceNotifications, error) {
	rows, err := s.store.ListSIPRouting(ctx)
	if err != nil {
		return 0, voiceNotifications{}, err
	}
	for _, row := range rows {
		if row.TenantID == tenantID && row.DomainID == "" {
			doc, err := s.document(row)
			return row.Revision, doc.Notifications.effective(), err
		}
	}
	return 0, voiceNotifications{}, storage.ErrNotFound
}

func (s *Server) GetVoiceNotifications(ctx context.Context, tenantID string) (VoiceNotificationView, error) {
	revision, settings, err := s.getVoiceNotificationSettings(ctx, tenantID)
	return notificationView(revision, settings), err
}

func (s *Server) changeVoiceNotifications(ctx context.Context, tenantID string, revision int64, mutate func(*voiceNotifications)) (VoiceNotificationView, error) {
	row, err := s.changeRouting(ctx, routingScope{tenantID: tenantID}, revision, func(row storage.SIPRoutingRecord) (routingDocument, error) {
		doc, err := s.document(row)
		if err != nil {
			return doc, err
		}
		settings := doc.Notifications.effective()
		mutate(&settings)
		doc.Notifications = &settings
		return doc, nil
	})
	if err != nil {
		return VoiceNotificationView{}, err
	}
	doc, err := s.document(row)
	return notificationView(row.Revision, doc.Notifications.effective()), err
}

func (s *Server) PutVoiceNotificationProfile(ctx context.Context, tenantID string, revision int64, language, voice string) (VoiceNotificationView, error) {
	if !notificationLanguageValid(language) || !notificationVoiceValid(voice) {
		return VoiceNotificationView{}, fmt.Errorf("%w: invalid notification language or voice", ErrSIPRoutingInvalid)
	}
	return s.changeVoiceNotifications(ctx, tenantID, revision, func(settings *voiceNotifications) {
		settings.Language, settings.Voice = language, voice
	})
}

func (s *Server) PutVoiceNotificationAudio(ctx context.Context, tenantID string, revision int64, language, kind string, audio []byte) (VoiceNotificationView, error) {
	if !notificationLanguageValid(language) || !slices.Contains(promptKinds, kind) {
		return VoiceNotificationView{}, storage.ErrNotFound
	}
	if audio != nil {
		pcm, err := promptPCM(audio)
		if err != nil {
			return VoiceNotificationView{}, fmt.Errorf("%w: %v", ErrSIPRoutingInvalid, err)
		}
		audio = wavePCM(pcm, 1)
	}
	return s.changeVoiceNotifications(ctx, tenantID, revision, func(settings *voiceNotifications) {
		if audio == nil {
			delete(settings.Custom[language], kind)
			return
		}
		if settings.Custom == nil {
			settings.Custom = make(map[string]map[string][]byte)
		}
		if settings.Custom[language] == nil {
			settings.Custom[language] = make(map[string][]byte)
		}
		settings.Custom[language][kind] = audio
	})
}

func (s *Server) GetVoiceNotificationAudio(ctx context.Context, tenantID, language, voice, kind string, builtin bool) ([]byte, error) {
	if !notificationLanguageValid(language) || !slices.Contains(promptKinds, kind) ||
		voice != "" && !notificationVoiceValid(voice) {
		return nil, storage.ErrNotFound
	}
	_, settings, err := s.getVoiceNotificationSettings(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if custom := settings.Custom[language][kind]; !builtin && custom != nil {
		return custom, nil
	}
	if voice == "" {
		voice = settings.Voice
	}
	stock, err := stockVoicePrompt(language, voice, kind)
	return stock.wav, err
}
