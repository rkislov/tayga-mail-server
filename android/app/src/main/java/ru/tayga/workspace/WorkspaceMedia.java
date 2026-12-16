package ru.tayga.workspace;

import android.content.Context;
import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.TimeUnit;
import java.util.function.BiConsumer;
import org.json.JSONArray;
import org.json.JSONObject;
import org.webrtc.AudioSource;
import org.webrtc.AudioTrack;
import org.webrtc.Camera2Enumerator;
import org.webrtc.DataChannel;
import org.webrtc.DefaultVideoDecoderFactory;
import org.webrtc.DefaultVideoEncoderFactory;
import org.webrtc.EglBase;
import org.webrtc.IceCandidate;
import org.webrtc.MediaConstraints;
import org.webrtc.MediaStream;
import org.webrtc.MediaStreamTrack;
import org.webrtc.PeerConnection;
import org.webrtc.PeerConnectionFactory;
import org.webrtc.RtpSender;
import org.webrtc.RtpTransceiver;
import org.webrtc.SdpObserver;
import org.webrtc.SessionDescription;
import org.webrtc.SurfaceTextureHelper;
import org.webrtc.VideoCapturer;
import org.webrtc.VideoSource;
import org.webrtc.VideoTrack;

final class WorkspaceMedia implements AutoCloseable {
    static final int PAGE_SIZE = 6;
    private static boolean initialized;
    private final Context context;
    private volatile Events events;
    private volatile boolean stopped;
    private EglBase egl;
    private PeerConnectionFactory factory;
    private PeerConnection peer;
    private AudioSource audioSource;
    private AudioTrack audio;
    private VideoSource videoSource;
    private VideoTrack video;
    private VideoCapturer capture;
    private SurfaceTextureHelper texture;
    private RtpSender micSender;
    private RtpSender cameraSender;
    private final android.media.AudioManager audioManager;
    private final int oldMode;

    private static synchronized void initialize(Context context) {
        if (initialized) return;
        PeerConnectionFactory.initialize(PeerConnectionFactory.InitializationOptions.builder(context).createInitializationOptions());
        initialized = true;
    }

    WorkspaceMedia(Context context, List<PeerConnection.IceServer> ice, BiConsumer<String, VideoTrack> remoteVideo) throws Exception {
        this.context = context.getApplicationContext();
        audioManager = context.getSystemService(android.media.AudioManager.class);
        oldMode = audioManager.getMode();
        try {
            initialize(this.context);
            var options = new PeerConnectionFactory.Options();
            options.networkIgnoreMask = PeerConnectionFactory.Options.ADAPTER_TYPE_LOOPBACK;
            var builder = PeerConnectionFactory.builder().setOptions(options);
            if (remoteVideo != null) {
                egl = EglBase.create();
                builder.setVideoEncoderFactory(new DefaultVideoEncoderFactory(egl.getEglBaseContext(), true, false));
                builder.setVideoDecoderFactory(new DefaultVideoDecoderFactory(egl.getEglBaseContext()));
            }
            factory = builder.createPeerConnectionFactory();
            createPeer(ice, remoteVideo);
            audioManager.setMode(android.media.AudioManager.MODE_IN_COMMUNICATION);
        } catch (LinkageError e) {
            close();
            throw new IOException("Native WebRTC is unavailable", e);
        } catch (Exception e) {
            close();
            throw e;
        }
    }

    private void createPeer(List<PeerConnection.IceServer> ice, BiConsumer<String, VideoTrack> remoteVideo) throws IOException {
        if (stopped) throw new IOException("Media closed");
        var config = new PeerConnection.RTCConfiguration(ice);
        config.sdpSemantics = PeerConnection.SdpSemantics.UNIFIED_PLAN;
        config.bundlePolicy = PeerConnection.BundlePolicy.MAXBUNDLE;
        config.enableIceGatheringOnAnyAddressPorts = true;
        events = new Events(remoteVideo);
        peer = factory.createPeerConnection(config, events);
        if (peer == null) throw new IOException("Cannot create peer connection");
    }

    boolean failed() { return events != null && events.failed; }
    boolean connected() { return events != null && events.connected; }
    static int receiverCount(int seats, int slot) {
        return seats > 20 ? PAGE_SIZE : seats - (slot < 0 ? 0 : 1);
    }

    // Only the transport changes. Keep the existing capture tracks, including
    // mute state. A restart must never request permission or open a device.
    void restartMeeting(List<PeerConnection.IceServer> ice, BiConsumer<String, VideoTrack> remoteVideo,
            int slot, int seats) throws IOException {
        if (peer != null) {
            peer.dispose();
            peer = null;
        }
        micSender = cameraSender = null;
        createPeer(ice, remoteVideo);
        prepareMeeting(slot, seats);
        if (audio != null && !micSender.setTrack(audio, false)) throw new IOException("Cannot restore microphone");
        if (video != null && !cameraSender.setTrack(video, false)) throw new IOException("Cannot restore camera");
    }

    void preparePhone() {
        audioSource = factory.createAudioSource(new MediaConstraints());
        audio = factory.createAudioTrack("tayga-phone", audioSource);
        audio.setEnabled(false);
        peer.addTrack(audio, List.of("tayga-phone"));
    }

    void prepareMeeting(int slot, int seats) throws IOException {
        if (seats < 1 || seats > 500 || slot >= seats || slot < -1) throw new IOException("Invalid SFU slots");
        if (slot >= 0) {
            micSender = transceiver(MediaStreamTrack.MediaType.MEDIA_TYPE_AUDIO, true).getSender();
            cameraSender = transceiver(MediaStreamTrack.MediaType.MEDIA_TYPE_VIDEO, true).getSender();
            transceiver(MediaStreamTrack.MediaType.MEDIA_TYPE_VIDEO, true);
        }
        int receivers = receiverCount(seats, slot);
        for (int i = 0; i < receivers; i++) {
            // Large rooms mix once and share only the first lane's screen.
            if (seats <= 20 || i == 0) transceiver(MediaStreamTrack.MediaType.MEDIA_TYPE_AUDIO, false);
            transceiver(MediaStreamTrack.MediaType.MEDIA_TYPE_VIDEO, false);
            if (seats <= 20 || i == 0) transceiver(MediaStreamTrack.MediaType.MEDIA_TYPE_VIDEO, false);
        }
    }

    private RtpTransceiver transceiver(MediaStreamTrack.MediaType kind, boolean send) {
        var direction = send ? RtpTransceiver.RtpTransceiverDirection.SEND_ONLY : RtpTransceiver.RtpTransceiverDirection.RECV_ONLY;
        var transceiver = peer.addTransceiver(kind, new RtpTransceiver.RtpTransceiverInit(direction));
        var codecs = send ? factory.getRtpSenderCapabilities(kind).codecs : factory.getRtpReceiverCapabilities(kind).codecs;
        String codec = kind == MediaStreamTrack.MediaType.MEDIA_TYPE_AUDIO ? "opus" : "VP8";
        var selected = codecs.stream().filter(entry -> codec.equalsIgnoreCase(entry.name))
                .collect(java.util.stream.Collectors.toList());
        if (!selected.isEmpty()) transceiver.setCodecPreferences(selected);
        return transceiver;
    }

    String offer() throws Exception {
        var created = new CompletableFuture<SessionDescription>();
        peer.createOffer(new DescriptionObserver(created), new MediaConstraints());
        var applied = new CompletableFuture<SessionDescription>();
        peer.setLocalDescription(new DescriptionObserver(applied), created.get(5, TimeUnit.SECONDS));
        applied.get(5, TimeUnit.SECONDS);
        events.gathering.await(8, TimeUnit.SECONDS);
        if (stopped) throw new IOException("Media closed");
        var candidates = events.candidates;
        var description = peer.getLocalDescription();
        if (description == null) throw new IOException("No local description");
        String sdp = description.description;
        if (sdp.contains("a=candidate:")) return sdp;
        if (candidates.isEmpty()) throw new IOException("No ICE candidates: " + peer.iceGatheringState() + ", audio=" + sdp.contains("m=audio"));
        String[] sections = sdp.split("(?m)(?=^m=)");
        for (IceCandidate candidate : candidates) {
            int section = candidate.sdpMLineIndex + 1;
            if (section > 0 && section < sections.length) sections[section] += "a=" + candidate.sdp + "\r\n";
        }
        return String.join("", sections);
    }

    void accept(String sdp) throws Exception {
        var applied = new CompletableFuture<SessionDescription>();
        peer.setRemoteDescription(new DescriptionObserver(applied), new SessionDescription(SessionDescription.Type.ANSWER, sdp));
        applied.get(5, TimeUnit.SECONDS);
    }

    synchronized void microphone(boolean enabled) {
        if (stopped) return;
        if (enabled && audio == null && micSender != null) {
            audioSource = factory.createAudioSource(new MediaConstraints());
            audio = factory.createAudioTrack("tayga-microphone", audioSource);
            micSender.setTrack(audio, false);
        }
        if (audio != null) audio.setEnabled(enabled);
    }

    synchronized void camera(boolean enabled) throws Exception {
        if (stopped) return;
        if (!enabled) {
            if (cameraSender != null) cameraSender.setTrack(null, false);
            closeCamera();
            return;
        }
        if (cameraSender == null || capture != null) return;
        try {
            var cameras = new Camera2Enumerator(context);
            for (String id : cameras.getDeviceNames()) {
                if (capture == null && cameras.isFrontFacing(id)) capture = cameras.createCapturer(id, null);
            }
            for (String id : cameras.getDeviceNames()) {
                if (capture == null) capture = cameras.createCapturer(id, null);
            }
            if (capture == null) throw new IOException("Camera unavailable");
            texture = SurfaceTextureHelper.create("TaygaCamera", egl.getEglBaseContext());
            videoSource = factory.createVideoSource(false);
            capture.initialize(texture, context, videoSource.getCapturerObserver());
            video = factory.createVideoTrack("tayga-camera", videoSource);
            capture.startCapture(640, 360, 24);
            cameraSender.setTrack(video, false);
        } catch (Exception e) {
            closeCamera();
            throw e;
        }
    }

    EglBase.Context videoContext() { return egl.getEglBaseContext(); }

    private void closeCamera() {
        if (capture != null) {
            try { capture.stopCapture(); } catch (InterruptedException e) { Thread.currentThread().interrupt(); }
            capture.dispose();
            capture = null;
        }
        if (video != null) { video.dispose(); video = null; }
        if (videoSource != null) { videoSource.dispose(); videoSource = null; }
        if (texture != null) { texture.dispose(); texture = null; }
    }

    // Called on exit even while the worker is waiting for ICE or HTTP.
    synchronized void silence() {
        stopped = true;
        if (events != null) events.gathering.countDown();
        if (audio != null) audio.setEnabled(false);
        if (video != null) video.setEnabled(false);
    }

    @Override public synchronized void close() {
        silence();
        closeCamera();
        if (peer != null) { peer.dispose(); peer = null; }
        if (audio != null) { audio.dispose(); audio = null; }
        if (audioSource != null) { audioSource.dispose(); audioSource = null; }
        if (factory != null) { factory.dispose(); factory = null; }
        if (egl != null) { egl.release(); egl = null; }
        audioManager.setMode(oldMode);
    }

    static List<PeerConnection.IceServer> iceServers(JSONObject joined) throws Exception {
        var result = new ArrayList<PeerConnection.IceServer>();
        JSONArray servers = joined.optJSONArray("ice_servers");
        if (servers == null) return result;
        for (int i = 0; i < servers.length(); i++) {
            JSONObject server = servers.getJSONObject(i);
            JSONArray urls = server.getJSONArray("urls");
            var list = new ArrayList<String>();
            for (int j = 0; j < urls.length(); j++) list.add(urls.getString(j));
            if (!list.isEmpty()) result.add(PeerConnection.IceServer.builder(list)
                    .setUsername(server.optString("username")).setPassword(server.optString("credential")).createIceServer());
        }
        return result;
    }

    // Each peer owns its callbacks and gathering latch. Late events from
    // a replaced peer cannot provide candidates to the next offer.
    private static final class Events implements PeerConnection.Observer {
        final BiConsumer<String, VideoTrack> remoteVideo;
        final CountDownLatch gathering = new CountDownLatch(1);
        final List<IceCandidate> candidates = new java.util.concurrent.CopyOnWriteArrayList<>();
        volatile boolean failed, connected;

        Events(BiConsumer<String, VideoTrack> remoteVideo) { this.remoteVideo = remoteVideo; }

        @Override public void onTrack(RtpTransceiver transceiver) {
            if (remoteVideo != null && transceiver.getReceiver().track() instanceof VideoTrack track) {
                remoteVideo.accept(transceiver.getMid(), track);
            }
        }
        @Override public void onIceGatheringChange(PeerConnection.IceGatheringState state) {
            if (state == PeerConnection.IceGatheringState.COMPLETE) gathering.countDown();
        }
        @Override public void onSignalingChange(PeerConnection.SignalingState state) {}
        @Override public void onIceConnectionChange(PeerConnection.IceConnectionState state) {
            failed = state == PeerConnection.IceConnectionState.FAILED;
            connected = state == PeerConnection.IceConnectionState.CONNECTED || state == PeerConnection.IceConnectionState.COMPLETED;
        }
        @Override public void onIceConnectionReceivingChange(boolean receiving) {}
        @Override public void onIceCandidate(IceCandidate candidate) { candidates.add(candidate); }
        @Override public void onIceCandidatesRemoved(IceCandidate[] candidates) {}
        @Override public void onAddStream(MediaStream stream) {}
        @Override public void onRemoveStream(MediaStream stream) {}
        @Override public void onDataChannel(DataChannel channel) {}
        @Override public void onRenegotiationNeeded() {}
    }

    private record DescriptionObserver(CompletableFuture<SessionDescription> result) implements SdpObserver {
        @Override public void onCreateSuccess(SessionDescription value) { result.complete(value); }
        @Override public void onSetSuccess() { result.complete(null); }
        @Override public void onCreateFailure(String error) { result.completeExceptionally(new IOException(error)); }
        @Override public void onSetFailure(String error) { result.completeExceptionally(new IOException(error)); }
    }
}
