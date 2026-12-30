// Command tayga-gomon runs the Gomon/LiveKit protocol adapter for Tayga video meetings.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tayga/tms/internal/mediaserver"
	"github.com/tayga/tms/internal/version"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	listen := flag.String("media-listen", "0.0.0.0:8444", "IPv4 UDP listener for browser WebRTC")
	public := flag.String("media-public-ip", "", "advertised IPv4 when behind NAT")
	control := flag.String("control-listen", ":9444", "private HTTPS signaling and cascade listener")
	cert := flag.String("cert", "", "HTTPS certificate chain PEM")
	key := flag.String("key", "", "HTTPS private key PEM")
	ca := flag.String("peer-ca", "", "optional CA PEM for other media nodes")
	recordSite := flag.String("record-site", "", "local site ID for two-site archive replication")
	recordReplicaSite := flag.String("record-replica-site", "", "expected remote archive site ID")
	recordReplicaURL := flag.String("record-replica-url", "", "HTTPS control origin of the media node at the remote site")
	restoreLive := flag.String("record-restore-live", "", "queue recovery of a confirmed part by UUID after isolating its source, then exit")
	summaryModel := flag.String("summary-model", "", "installed local Ollama model for meeting summaries (empty uses extractive summaries)")
	captionEngine := flag.String("caption-engine", "", "local streaming caption executable (empty disables captions)")
	captionModel := flag.String("caption-model", "", "absolute directory of the offline speech model")
	captionTranslations := flag.String("caption-translations", "", "absolute directory of offline translation models")
	captionSource := flag.String("caption-source", "ru", "GigaAM-v4 input language: ru or en")
	captionRooms := flag.Int("caption-rooms", 4, "maximum simultaneous caption workers per SFU")
	captionNodes := flag.String("caption-nodes", "", "comma separated unix:///absolute/socket or tls://host:port speech nodes")
	captionNodeCA := flag.String("caption-node-ca", "", "dedicated speech service CA PEM")
	captionNodeCert := flag.String("caption-node-cert", "", "speech service client certificate PEM")
	captionNodeKey := flag.String("caption-node-key", "", "speech service client key PEM")
	captionWarm := flag.Int("caption-warm", 0, "preload up to 8 unused caption workers within the caption-rooms limit")
	recordLive := flag.Bool("record-live-replica", false, "transfer in-progress capture checkpoints to the paired site")
	recordClassifier := flag.String("record-classifier", "", "absolute path of local minutes classifier for completed recordings only")
	recordSpeech := flag.String("record-speech", "", "absolute path to the local offline recognizer")
	recordSpeechModel := flag.String("record-speech-model", "", "absolute path to the installed speech model")
	recordDir := flag.String("record-dir", "", "private absolute archive path (empty disables recording)")
	recordFFmpeg := flag.String("record-ffmpeg", "ffmpeg", "path to FFmpeg with VP8, libx264 and AAC")
	recordAudio := flag.String("record-audio", "aac", "mixed and per-microphone files: aac (48 kbps mix and 32-48 kbps microphone M4A) or wav (PCM)")
	recordHeight := flag.Int("record-height", 720, "MP4 output height: 360, 720, 1080, 2160")
	recordKbps := flag.Int("record-kbps", 0, "MP4 video peak kbps, 128..50000 (0 selects by height)")
	recordLimit := flag.Duration("record-limit", 2*time.Hour, "maximum recording time, up to 2h")
	recordRetention := flag.Duration("record-retention", 0, "archive retention (0 keeps files)")
	capacity := flag.Int("capacity", 128, "maximum simultaneous WebRTC connections")
	tokenEnv := flag.String("token-env", "TAYGA_MEDIA_TOKEN", "environment variable containing the shared media control token")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(version.For("tayga-gomon"))
		return nil
	}
	if *restoreLive != "" {
		if err := mediaserver.QueueLiveRecovery(*recordDir, *recordReplicaSite, *restoreLive); err != nil {
			return err
		}
		fmt.Println("Recovery queued. The paired media service checks requests at startup and once a minute.")
		return nil
	}
	token := os.Getenv(*tokenEnv)
	if *cert == "" || *key == "" || len(token) < 32 || len(token) > 256 {
		return errors.New("certificate, key and a 32–256 byte media control token are required")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	gomon, err := mediaserver.GomonFromEnv()
	if err != nil {
		return err
	}
	node, err := mediaserver.Start(ctx, mediaserver.Options{Gomon: gomon,
		Listen: *listen, PublicIP: *public, Token: token, CAFile: *ca, Capacity: *capacity,
		RecordSite: *recordSite, RecordReplicaSite: *recordReplicaSite, RecordReplicaURL: *recordReplicaURL,
		SummaryModel: *summaryModel, RecordClassifier: *recordClassifier, CaptionEngine: *captionEngine, CaptionModel: *captionModel, CaptionTranslations: *captionTranslations, CaptionSource: *captionSource, CaptionRooms: *captionRooms, CaptionWarm: *captionWarm,
		CaptionNodes: *captionNodes, CaptionNodeCA: *captionNodeCA, CaptionNodeCert: *captionNodeCert, CaptionNodeKey: *captionNodeKey,
		RecordLiveReplica: *recordLive, RecordSpeech: *recordSpeech, RecordSpeechModel: *recordSpeechModel,
		RecordAudio: *recordAudio,
		RecordDir:   *recordDir, RecordFFmpeg: *recordFFmpeg, RecordHeight: *recordHeight, RecordKbps: *recordKbps, RecordLimit: *recordLimit, RecordRetention: *recordRetention,
	})
	if err != nil {
		return err
	}
	defer node.Close()
	server := &http.Server{
		Addr: *control, Handler: node, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
		TLSConfig: &tls.Config{MinVersion: tls.VersionTLS12},
	}
	errs := make(chan error, 1)
	go func() { errs <- server.ListenAndServeTLS(*cert, *key) }()
	log.Printf("tayga-gomon signaling %s, WebRTC %s, capacity %d", *control, *listen, *capacity)
	select {
	case err := <-errs:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, stop := context.WithTimeout(context.Background(), 8*time.Second)
		defer stop()
		return server.Shutdown(shutdown)
	}
	return nil
}
