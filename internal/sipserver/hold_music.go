package sipserver

import (
	"context"
	"embed"
	"encoding/binary"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/tayga/tms/internal/storage"
)

const (
	DefaultHoldTrack  = "morning"
	MaxHoldMusicBytes = 120*16000 + 44
)

//go:embed hold_music/*.wav
var holdMusicAssets embed.FS

var holdTrackNames = []string{DefaultHoldTrack, "canopy", "shore"}

type HoldMusicTarget struct {
	TenantID, DomainID, Queue string
}

type holdMusicSettings struct {
	Track        string `json:"track,omitempty"`
	Audio        []byte `json:"audio,omitempty"`
	AnnounceWait *bool  `json:"announce_wait,omitempty"`
}

type HoldMusicView struct {
	Revision     int64    `json:"revision"`
	Track        string   `json:"track"`
	Tracks       []string `json:"tracks"`
	HasCustom    bool     `json:"has_custom"`
	AnnounceWait bool     `json:"announce_wait"`
}

type holdMusicPlayback struct {
	pcm          []byte
	announceWait bool
}

var stockHoldMusic = sync.OnceValues(func() (map[string]stockPrompt, error) {
	out := make(map[string]stockPrompt, len(holdTrackNames))
	for _, name := range holdTrackNames {
		wav, err := holdMusicAssets.ReadFile("hold_music/" + name + ".wav")
		if err != nil {
			return nil, err
		}
		pcm, err := readMonoPCM(wav, MaxHoldMusicBytes, MaxHoldMusicBytes-44)
		if err != nil {
			return nil, fmt.Errorf("invalid hold music track %q: %w", name, err)
		}
		out[name] = stockPrompt{wav: wav, pcm: pcm}
	}
	return out, nil
})

func (settings holdMusicSettings) announcesWait() bool {
	return settings.AnnounceWait == nil || *settings.AnnounceWait
}

func (settings holdMusicSettings) trackName() string {
	if settings.Track == "" {
		return "inherit"
	}
	return settings.Track
}

func (settings holdMusicSettings) clip(track string) (stockPrompt, error) {
	if track == "custom" {
		pcm, err := readMonoPCM(settings.Audio, MaxHoldMusicBytes, MaxHoldMusicBytes-44)
		return stockPrompt{wav: settings.Audio, pcm: pcm}, err
	}
	tracks, err := stockHoldMusic()
	if err != nil {
		return stockPrompt{}, err
	}
	if track == "inherit" {
		track = DefaultHoldTrack
	}
	builtin, ok := tracks[track]
	if !ok {
		return stockPrompt{}, fmt.Errorf("unknown hold music track")
	}
	return builtin, nil
}

func (target HoldMusicTarget) settings(doc routingDocument) (holdMusicSettings, error) {
	if target.Queue == "" {
		return doc.HoldMusic, nil
	}
	if !slices.ContainsFunc(doc.Voice.Queues, func(queue VoiceQueue) bool { return queue.Extension == target.Queue }) {
		return holdMusicSettings{}, storage.ErrNotFound
	}
	return doc.QueueMusic[target.Queue], nil
}

func holdMusicView(revision int64, settings holdMusicSettings) HoldMusicView {
	return HoldMusicView{Revision: revision, Track: settings.trackName(), Tracks: slices.Clone(holdTrackNames),
		HasCustom: len(settings.Audio) != 0, AnnounceWait: settings.announcesWait()}
}

func (s *Server) getHoldMusic(ctx context.Context, target HoldMusicTarget) (int64, holdMusicSettings, error) {
	row, err := s.routingRecord(ctx, target.TenantID, target.DomainID)
	if err != nil {
		return 0, holdMusicSettings{}, err
	}
	doc, err := s.document(row)
	if err != nil {
		return 0, holdMusicSettings{}, err
	}
	settings, err := target.settings(doc)
	return row.Revision, settings, err
}

func (s *Server) GetHoldMusic(ctx context.Context, target HoldMusicTarget) (HoldMusicView, error) {
	revision, settings, err := s.getHoldMusic(ctx, target)
	return holdMusicView(revision, settings), err
}

func (s *Server) SetHoldMusic(ctx context.Context, target HoldMusicTarget, revision int64, track string, announceWait *bool) (HoldMusicView, error) {
	if track != "inherit" && track != "custom" && !slices.Contains(holdTrackNames, track) {
		return HoldMusicView{}, fmt.Errorf("%w: unknown SIP hold music track", ErrSIPRoutingInvalid)
	}
	return s.changeHoldMusic(ctx, target, revision, func(settings *holdMusicSettings) {
		settings.Track = track
		if target.Queue != "" {
			settings.AnnounceWait = announceWait
		}
	})
}

func (s *Server) UploadHoldMusic(ctx context.Context, target HoldMusicTarget, revision int64, wav []byte) (HoldMusicView, error) {
	pcm, err := readMonoPCM(wav, MaxHoldMusicBytes, MaxHoldMusicBytes-44)
	if err != nil || len(pcm) < 16000 {
		return HoldMusicView{}, fmt.Errorf("%w: use 8 kHz mono PCM WAV between 1 and 120 seconds", ErrSIPRoutingInvalid)
	}
	// Keep downloaded previews and RTP playback at the same, soft level.
	const limit = 6500
	var peak int
	for i := 0; i < len(pcm); i += 2 {
		sample := int(int16(binary.LittleEndian.Uint16(pcm[i:])))
		peak = max(peak, sample, -sample)
	}
	if peak > limit {
		for i := 0; i < len(pcm); i += 2 {
			sample := int(int16(binary.LittleEndian.Uint16(pcm[i:])))
			binary.LittleEndian.PutUint16(pcm[i:], uint16(int16(sample*limit/peak)))
		}
	}
	return s.changeHoldMusic(ctx, target, revision, func(settings *holdMusicSettings) {
		settings.Track, settings.Audio = "custom", wavePCM(pcm, 1)
	})
}

func (s *Server) changeHoldMusic(ctx context.Context, target HoldMusicTarget, revision int64, mutate func(*holdMusicSettings)) (HoldMusicView, error) {
	var settings holdMusicSettings
	row, err := s.changeRouting(ctx, routingScope{target.TenantID, target.DomainID}, revision, func(row storage.SIPRoutingRecord) (routingDocument, error) {
		doc, err := s.document(row)
		if err != nil {
			return doc, err
		}
		settings, err = target.settings(doc)
		if err != nil {
			return doc, err
		}
		mutate(&settings)
		if settings.Track == "custom" && len(settings.Audio) == 0 {
			return doc, fmt.Errorf("%w: upload a custom music track first", ErrSIPRoutingInvalid)
		}
		if target.Queue == "" {
			doc.HoldMusic = settings
		} else {
			if doc.QueueMusic == nil {
				doc.QueueMusic = make(map[string]holdMusicSettings)
			}
			doc.QueueMusic[target.Queue] = settings
		}
		return doc, nil
	})
	return holdMusicView(row.Revision, settings), err
}

func (s *Server) HoldMusicAudio(ctx context.Context, target HoldMusicTarget, track string) ([]byte, error) {
	_, settings, err := s.getHoldMusic(ctx, target)
	if err != nil {
		return nil, err
	}
	if track == "" {
		track = settings.trackName()
	}
	if track == "inherit" && target.Queue != "" {
		routes := s.routing.active.Load()
		if voice := routes.voice[target.TenantID]; voice != nil {
			if queue := voice.queues[target.Queue]; queue != nil {
				pcm := s.inheritedHoldMusic(ctx, target.TenantID, "", queue, routes)
				return wavePCM(pcm, 1), nil
			}
		}
	}
	clip, err := settings.clip(track)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSIPRoutingInvalid, err)
	}
	return clip.wav, nil
}

func (s *Server) holdMusicForQueue(ctx context.Context, tenantID, callerID string, queue *VoiceQueue, routes *routingSnapshot) holdMusicPlayback {
	playback, found := routes.queueMusic[queueKey{tenantID, queue.Extension}]
	if !found {
		playback.announceWait = true
	}
	if playback.pcm == nil {
		playback.pcm = s.inheritedHoldMusic(ctx, tenantID, callerID, queue, routes)
	}
	return playback
}

func (s *Server) inheritedHoldMusic(ctx context.Context, tenantID, callerID string, queue *VoiceQueue, routes *routingSnapshot) []byte {
	if routes.domainMusicTenants[tenantID] {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		directory, err := s.store.ListSIPExtensions(ctx, tenantID)
		if err == nil {
			domainID := holdQueueDomain(directory, queue.Agents, callerID)
			if track := routes.domainMusic[routingScope{tenantID, domainID}]; track != nil {
				return track
			}
		}
	}
	return routes.defaultMusic
}

// A queue with agents in one domain inherits that domain. A shared queue
// inherits the caller's domain when the caller has a local SIP account.
func holdQueueDomain(directory []storage.SIPDirectoryEntry, agents []string, callerID string) string {
	members := make(map[string]bool, len(agents))
	for _, extension := range agents {
		members[extension] = true
	}
	domain, callerDomain := "", ""
	shared := false
	for _, line := range directory {
		if line.UserID == callerID {
			callerDomain = line.DomainID
		}
		if members[line.Extension] {
			shared = shared || domain != "" && domain != line.DomainID
			domain = line.DomainID
		}
	}
	if shared || domain == "" {
		return callerDomain
	}
	return domain
}

func (s *Server) callbackHoldMusic(tenantID, domainID, number string, routes *routingSnapshot) []byte {
	if track := routes.queueMusic[queueKey{tenantID, number}].pcm; track != nil {
		return track
	}
	if track := routes.domainMusic[routingScope{tenantID, domainID}]; track != nil {
		return track
	}
	return routes.defaultMusic
}

func waitTimeWords(language string, duration time.Duration) []string {
	seconds := int((duration + time.Second - 1) / time.Second)
	russian := language == "ru"
	words := []string{}
	minutes := seconds / 60
	if minutes > 0 {
		words = clockNumber(words, minutes, russian)
		words = append(words, clockUnit("minute", minutes, russian))
	}
	if remainder := seconds % 60; remainder > 0 {
		if minutes > 0 && !russian {
			words = append(words, "and")
		}
		words = clockNumber(words, remainder, russian)
		words = append(words, clockUnit("second", remainder, russian))
	}
	return words
}

var stockWaitPrefixes = sync.OnceValues(func() (map[string][]byte, error) {
	prefixes := make(map[string][]byte)
	for _, language := range notificationLanguages {
		for _, voice := range notificationVoices {
			key := language + "/" + voice
			wav, err := stockVoiceFS.ReadFile("voice_prompts/" + key + "/queue_remaining.wav")
			if err != nil {
				return nil, err
			}
			pcm, err := promptPCM(wav)
			if err != nil {
				return nil, err
			}
			prefixes[key] = pcm
		}
	}
	return prefixes, nil
})

func waitTimeAnnouncement(language, voice string, duration time.Duration) ([]byte, error) {
	prefixes, err := stockWaitPrefixes()
	if err != nil {
		return nil, err
	}
	number, err := clockAnnouncement(language, voice, waitTimeWords(language, duration))
	if err != nil {
		return nil, err
	}
	return slices.Concat(prefixes[language+"/"+voice], number), nil
}
