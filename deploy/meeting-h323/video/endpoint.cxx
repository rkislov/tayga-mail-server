// SPDX-License-Identifier: Apache-2.0
// One H.323 call per worker. H.225 and H.245 stay in H323Plus.
// RTP sockets, SIP transactions and the media policy live in bridge.py.
#include <ptlib.h>
#include <ptlib/pprocess.h>
#include <h323.h>
#include <h323pdu.h>
#include <h245.h>
#include <codec/opalplugin.h>
#include <cstring>
#include <mutex>
#include <sstream>
#include <iostream>

static std::mutex outLock, callLock;
static PString localIP, remoteIP, callToken;
static unsigned rtpBase;
static bool terminal;
static unsigned audioPT = 0;
// H.241 generic parameter 41 uses a bit string (not SPS profile_idc).
static int profileMask;
static void event(const std::string &msg) {
    std::lock_guard<std::mutex> hold(outLock);
    std::cout << msg << std::endl;
}

class AVC : public H323GenericVideoCapability {
    PCLASSINFO(AVC, H323GenericVideoCapability);
public:
    AVC() : H323GenericVideoCapability(OpalPluginCodec_Identifer_H264_Generic, 20480) {}
    PObject *Clone() const override { return new AVC(*this); }
    PBoolean OnReceivedPDU(const H245_VideoCapability &pdu, CommandType type) override {
        if (!H323GenericVideoCapability::OnReceivedPDU(pdu, type)) return false;
        OpalMediaFormat &fmt = GetWritableMediaFormat();
        if (!(fmt.GetOptionInteger("Generic Parameter 41") & profileMask) ||
            fmt.GetOptionInteger("Generic Parameter 42") < 71) return false;
        fmt.SetOptionInteger("Generic Parameter 41", profileMask);
        fmt.SetOptionInteger("Generic Parameter 42", 71);
        return true;
    }
    PString GetFormatName() const override { return "Tayga-H.264"; }
    H323Codec *CreateCodec(H323Codec::Direction) const override { return NULL; }
};

// H.241 does not assign an HEVC capability. Use a distinct H.245 UUID
// for the complete Tayga profile: Main, Main tier, level 3.1, RFC 7798
// single stream without DON, 90 kHz clock, parameter sets in-band.
static const BYTE hevcUUID[16] = {
    0xae,0x33,0x08,0x5d,0xb4,0x65,0x42,0x4b,0xab,0x31,0xba,0xa3,0x63,0x41,0xad,0x12
};

class HEVC : public H323GenericVideoCapability {
    PCLASSINFO(HEVC, H323GenericVideoCapability);
public:
    // The base class initialises an ASN.1 OID. Change the CHOICE before
    // use, so a private profile never claims a standard codec OID.
    HEVC() : H323GenericVideoCapability("0.0", 20480) {
        identifier->SetTag(H245_CapabilityIdentifier::e_uuid);
        PASN_OctetString &uuid = *identifier;
        uuid.SetValue(hevcUUID, sizeof(hevcUUID));
    }
    PObject *Clone() const override { return new HEVC(*this); }
    PString GetIdentifier() const override { return "uuid:ae33085d-b465-424b-ab31-baa36341ad12"; }
    PString GetFormatName() const override { return "Tayga-H.265"; }
    H323Codec *CreateCodec(H323Codec::Direction) const override { return NULL; }
    Comparison Compare(const PObject &obj) const override {
        return PIsDescendant(&obj, HEVC) ? EqualTo : LessThan;
    }
    PBoolean IsMatch(const PASN_Choice &pdu) const override {
        if (pdu.GetTag() != H245_VideoCapability::e_genericVideoCapability) return false;
        const H245_GenericCapability &cap = (const H245_GenericCapability &)pdu.GetObject();
        if (cap.m_capabilityIdentifier.GetTag() != H245_CapabilityIdentifier::e_uuid) return false;
        const PASN_OctetString &uuid = cap.m_capabilityIdentifier;
        return uuid.GetValue().GetSize() == sizeof(hevcUUID) &&
               std::memcmp((const BYTE *)uuid.GetValue(),hevcUUID,sizeof(hevcUUID)) == 0;
    }
    PBoolean OnReceivedPDU(const H245_VideoCapability &pdu, CommandType type) override {
        if (!IsMatch(pdu)) return false;
        const H245_GenericCapability &cap = pdu;
        if (cap.HasOptionalField(H245_GenericCapability::e_collapsing) ||
            cap.HasOptionalField(H245_GenericCapability::e_transport)) return false;
        return H323GenericVideoCapability::OnReceivedPDU(pdu, type);
    }
};

static void parameter(OpalMediaFormat &fmt, const char *name, int id, int value, bool bits) {
    OpalMediaOption::H245GenericInfo info = {};
    info.ordinal = id;
    info.mode = OpalMediaOption::H245GenericInfo::Collapsing;
    info.integerType = bits ? OpalMediaOption::H245GenericInfo::BooleanArray :
                              OpalMediaOption::H245GenericInfo::UnsignedInt;
    auto option = new OpalMediaOptionUnsigned(name, true, OpalMediaOption::MinMerge, value);
    option->SetH245Generic(info);
    fmt.AddOption(option);
}

// No audio codec plug-ins are loaded here. H.245 negotiates one exact
// profile pinned by the administrator. The Go gateway owns the PCM bridge.
class ExternalAudio : public H323AudioCapability {
    PCLASSINFO(ExternalAudio,H323AudioCapability);
    unsigned tag;
    PString name;
public:
    ExternalAudio(unsigned subtype, const char *label, unsigned frames)
        : H323AudioCapability(frames,frames), tag(subtype), name(label) {}
    PObject *Clone() const override { return new ExternalAudio(*this); }
    unsigned GetSubType() const override { return tag; }
    PString GetFormatName() const override { return name; }
    H323Codec *CreateCodec(H323Codec::Direction) const override { return NULL; }
    PBoolean OnSendingPDU(H245_AudioCapability &pdu,unsigned frames) const override {
        if (tag != H245_AudioCapability::e_g7231)
            return H323AudioCapability::OnSendingPDU(pdu,frames);
        pdu.SetTag(tag);
        H245_AudioCapability_g7231 &g = pdu;
        g.m_maxAl_sduAudioFrames = frames;
        g.m_silenceSuppression = false;
        return true;
    }
    PBoolean OnReceivedPDU(const H245_AudioCapability &pdu,unsigned &frames) override {
        if (tag != H245_AudioCapability::e_g7231)
            return H323AudioCapability::OnReceivedPDU(pdu,frames);
        if (pdu.GetTag() != tag) return false;
        const H245_AudioCapability_g7231 &g = pdu;
        frames = g.m_maxAl_sduAudioFrames;
        return frames > 0;
    }
};

class Siren : public H323GenericAudioCapability {
    PCLASSINFO(Siren,H323GenericAudioCapability);
    bool extended;
public:
    Siren(bool annex) : H323GenericAudioCapability(1,1,
        annex ? OpalPluginCodec_Identifer_G7221ext : OpalPluginCodec_Identifer_G7221,
        annex ? 480 : 320), extended(annex) {}
    PObject *Clone() const override { return new Siren(*this); }
    PString GetFormatName() const override { return extended ? "Tayga-G7221C" : "Tayga-G7221"; }
    H323Codec *CreateCodec(H323Codec::Direction) const override { return NULL; }
    PBoolean OnReceivedPDU(const H245_AudioCapability &pdu,unsigned &frames,CommandType type) override {
        if (!H323GenericAudioCapability::OnReceivedPDU(pdu,frames,type)) return false;
        const H245_GenericCapability &g = pdu;
        if (!g.HasOptionalField(H245_GenericCapability::e_maxBitRate) ||
            g.m_maxBitRate != (extended ? 480u : 320u)) return false;
        return !extended || (GetMediaFormat().GetOptionInteger("Generic Parameter 2") & 16);
    }
};

static H323AudioCapability *audioCapability() {
    using PT = RTP_DataFrame::PayloadTypes;
    switch (audioPT) {
    case 0: return new H323_G711Capability(H323_G711Capability::muLaw);
    case 8: return new H323_G711Capability(H323_G711Capability::ALaw);
    case 18: return new ExternalAudio(H245_AudioCapability::e_g729AnnexA,OPAL_G729A,2);
    case 4: return new ExternalAudio(H245_AudioCapability::e_g7231,OPAL_G7231_6k3,1);
    case 9: {
        auto cap = new ExternalAudio(H245_AudioCapability::e_g722_64k,"Tayga-G722",20);
        cap->GetWritableMediaFormat() = OpalMediaFormat("Tayga-G722",1,(PT)9,true,64000,8,8,8);
        return cap;
    }
    default: {
        bool annex = audioPT == 114;
        auto cap = new Siren(annex);
        auto &fmt = cap->GetWritableMediaFormat();
        fmt = OpalMediaFormat(annex ? "Tayga-G7221C" : "Tayga-G7221",1,(PT)audioPT,true,
                              annex ? 48000 : 32000,annex ? 120 : 80,annex ? 640 : 320,annex ? 32 : 16);
        // This build of H323Plus clamps maxBitRate to the format option even for audio.
        fmt.AddOption(new OpalMediaOptionUnsigned(OpalVideoFormat::MaxBitRateOption, true,
                      OpalMediaOption::MinMerge, annex ? 48000 : 32000));
        parameter(fmt,"Generic Parameter 1",1,1,false);
        if (annex) parameter(fmt,"Generic Parameter 2",2,16,true);
        return cap;
    }
    }
}

class Media : public H323_ExternalRTPChannel {
    PCLASSINFO(Media, H323_ExternalRTPChannel);
    int slot;
public:
    Media(H323Connection &conn, const H323Capability &cap, Directions dir, unsigned id, int n)
        : H323_ExternalRTPChannel(conn, cap, dir, id, PIPSocket::Address(localIP), rtpBase+2*n), slot(n) {
        rtpPayloadType = (RTP_DataFrame::PayloadTypes)(n == 0 ? audioPT : 95+n);
    }
    PBoolean OnReceivedPDU(const H245_H2250LogicalChannelParameters &p, unsigned &error) override {
        if (p.HasOptionalField(H245_H2250LogicalChannelParameters::e_dynamicRTPPayloadType)
            && !SetDynamicRTPPayloadType(p.m_dynamicRTPPayloadType)) return false;
        return H323_ExternalRTPChannel::OnReceivedPDU(p,error);
    }
    PBoolean OnReceivedAckPDU(const H245_H2250LogicalChannelAckParameters &p) override {
        if (p.HasOptionalField(H245_H2250LogicalChannelAckParameters::e_dynamicRTPPayloadType)
            && !SetDynamicRTPPayloadType(p.m_dynamicRTPPayloadType)) return false;
        // The slave proposes session zero for a new presentation. Record
        // the dynamic ID assigned by the H.245 master in the channel ACK.
        if (slot == 2 && sessionID == 0 &&
            p.HasOptionalField(H245_H2250LogicalChannelAckParameters::e_sessionID)
            && p.m_sessionID > 2) sessionID = p.m_sessionID;
        return H323_ExternalRTPChannel::OnReceivedAckPDU(p);
    }
    PBoolean Start() override {
        PIPSocket::Address ip;
        WORD port = 0;
        if (!GetRemoteMediaAddress().GetIpAndPort(ip, port)) {
            if (!GetRemoteMediaControlAddress().GetIpAndPort(ip, port) || port == 0) return false;
            --port;
        }
        if (ip.AsString() != remoteIP || port < 1024 || port == 65535) return false;
        if (!H323_ExternalRTPChannel::Start()) return false;
        std::ostringstream s;
        s << "MEDIA " << slot << ' ' << (GetDirection() == IsReceiver ? "RX" : "TX")
          << ' ' << port << ' ' << int(GetRTPPayloadType()) << ' ' << GetSessionID();
        event(s.str());
        return true;
    }
};

class Connection : public H323Connection {
    PCLASSINFO(Connection, H323Connection);
public:
    Connection(H323EndPoint &ep, unsigned ref) : H323Connection(ep, ref) {}
    H323Channel *CreateRealTimeLogicalChannel(const H323Capability &cap,
                   H323Channel::Directions dir, unsigned session,
                   const H245_H2250LogicalChannelParameters *, RTP_QOS *) override {
        int n = session == 1 ? 0 : (session == 2 ? 1 : 2);
        if (n == 0 && cap.GetMainType() != H323Capability::e_Audio) return NULL;
        if (n != 0 && cap.GetMainType() != H323Capability::e_Video) return NULL;
        if (n == 2 && ((dir == H323Channel::IsReceiver) != terminal)) return NULL;
        return new Media(*this,cap,dir,session,n);
    }
    void OnClosedLogicalChannel(const H323Channel &channel) override {
        const unsigned id = channel.GetSessionID();
        std::ostringstream s;
        s << "CLOSED " << (id == 1 ? 0 : (id == 2 ? 1 : 2)) << ' '
          << (channel.GetDirection() == H323Channel::IsReceiver ? "RX" : "TX");
        event(s.str());
        H323Connection::OnClosedLogicalChannel(channel);
    }
    void OpenExtendedVideoSessionDenied() override { event("NO_H239"); }
    PBoolean AcceptH239ControlRequest(PBoolean &delay) override {
        delay = false;
        if (terminal) event("TOKEN_RECEIVED");
        return terminal;
    }
};

class Endpoint : public H323EndPoint {
    PCLASSINFO(Endpoint, H323EndPoint);
public:
    Endpoint(const OpalVideoFormat &fmt, bool hevc) {
        DisableFastStart(true);
        DisableH245Tunneling(false);
        SetLocalUserName("Tayga");
        autoStartTransmitVideo = autoStartReceiveVideo = true;
        autoStartTransmitExtVideo = false;
        autoStartReceiveExtVideo = terminal;
        SetInitialBandwidth(60000);
        SetCapability(0,0,audioCapability());
        H323GenericVideoCapability *video;
        if (hevc) video = new HEVC;
        else video = new AVC;
        video->GetWritableMediaFormat() = fmt;
        SetCapability(0,1,video);
        auto slides = new H323CodecExtendedVideoCapability;
        slides->AddCapability(video);
        SetCapability(0,2,slides);
        SetCapability(0,3,new H323ControlExtendedVideoCapability);
    }
    H323Connection *CreateConnection(unsigned ref) override { return new Connection(*this,ref); }
    PBoolean OnIncomingCall(H323Connection &c, const H323SignalPDU &, H323SignalPDU &) override {
        PIPSocket::Address peer;
        WORD port;
        if (terminal || !c.GetSignallingChannel()->GetRemoteAddress().GetIpAndPort(peer,port)
                     || peer.AsString() != remoteIP) return false;
        std::lock_guard<std::mutex> hold(callLock);
        if (!callToken.IsEmpty()) return false;
        callToken = c.GetCallToken();
        return true;
    }
    H323Connection::AnswerCallResponse OnAnswerCall(H323Connection &,const PString &,
                              const H323SignalPDU &setup,H323SignalPDU &) override {
        PString number;
        if (!setup.GetDestinationE164(number) || number.IsEmpty() || number.GetLength() > 15 ||
            number.FindSpan("0123456789") != P_MAX_INDEX) return H323Connection::AnswerCallDenied;
        event("CALL " + std::string((const char *)number));
        return H323Connection::AnswerCallPending;
    }
    void OnConnectionEstablished(H323Connection &,const PString &) override { event("UP"); }
    void OnConnectionCleared(H323Connection &,const PString &token) override {
        std::lock_guard<std::mutex> hold(callLock);
        if (terminal || token == callToken) event("END");
    }
};

// In a pool the dispatcher has already accepted the TCP socket and verified
// its source address. Hand the original non-blocking descriptor to PTLib so
// signalling and tunnelled control retain the real peer, with no TCP proxy.
class AcceptedSocket : public PTCPSocket {
public:
    explicit AcceptedSocket(int fd) : PTCPSocket(1720) { os_handle = fd; }
};

class AcceptedListener : public H323ListenerTCP {
    int fd;
public:
    AcceptedListener(H323EndPoint &ep, int socket)
        : H323ListenerTCP(ep, PIPSocket::Address(localIP), 1720), fd(socket) {}
    H323TransportAddress GetTransportAddress() const override {
        return H323TransportAddress(localAddress, 1720);
    }
    PBoolean Open() override {
        // H323ListenerTCP's dispatch thread calls Accept while listener is
        // open. Never accept traffic from this short-lived loopback socket.
        listener.SetPort(0);
        return listener.Listen(PIPSocket::Address("127.0.0.1"), 1);
    }
    H323Transport *Accept(const PTimeInterval &) override {
        listener.Close();
        auto socket = new AcceptedSocket(fd);
        H323Transport *channel = CreateTransport(PIPSocket::Address(localIP));
        channel->FinaliseSecurity(socket);
        if (channel->Open(socket) && channel->SecureAccept()) return channel;
        delete channel;
        event("END");
        return NULL;
    }
};

class Handler : public PProcess {
    PCLASSINFO(Handler, PProcess);
public:
    Handler() : PProcess("Tayga","H323Video",1,0,ReleaseCode,1) {}
    void Main() override {
        PArgList &args = GetArguments();
        if (args.GetCount()!=4 && (args.GetCount()!=5 || args[3]!="listen")) { SetTerminationValue(64); return; }
        if (getenv("H323_TEST_TRACE")) PTrace::Initialise(5,NULL,PTrace::FileAndLine);
        localIP = args[0];
        remoteIP = args[1];
        rtpBase = args[2].AsUnsigned();
        terminal = args[3] != "listen";
        const char *audio = getenv("TAYGA_H323_AUDIO");
        std::string codec = audio ? audio : "pcmu";
        if (codec == "pcma") audioPT = 8;
        else if (codec == "g722") audioPT = 9;
        else if (codec == "g723") audioPT = 4;
        else if (codec == "g729a") audioPT = 18;
        else if (codec == "g7221") audioPT = 111;
        else if (codec == "g7221c") audioPT = 114;
        else if (codec != "pcmu") { SetTerminationValue(64); return; }
        const char *value = getenv("TAYGA_H323_PROFILE");
        std::string profile = value ? value : "baseline";
        bool hevc = profile == "hevc";
        if (!hevc && profile != "high" && profile != "baseline") { SetTerminationValue(64); return; }
        OpalVideoFormat video(hevc ? "Tayga-H.265" : "Tayga-H.264",
                              (RTP_DataFrame::PayloadTypes)96,1280,720,30,2048000);
        if (!hevc) {
            profileMask = profile == "high" ? 8 : 64;
            parameter(video,"Generic Parameter 41",41,profileMask,true);
            parameter(video,"Generic Parameter 42",42,71,false);
            video.AddOption(new OpalMediaOptionString(PLUGINCODEC_MEDIA_PACKETIZATION,true,
                             OpalPluginCodec_Identifer_H264_NonInterleaved));
        }
        Endpoint ep(video,hevc);
        if (terminal) {
            // Pool checks use two real caller addresses in the network namespace.
            H323Transport *tx = localIP == remoteIP ? NULL : new H323TransportTCP(ep,PIPSocket::Address(localIP));
            if (!ep.MakeCall(args[3] + "@" + remoteIP + ":1720",tx,callToken)) { event("END");return; }
        } else {
            H323ListenerTCP *listener = args.GetCount() == 5
                ? new AcceptedListener(ep, args[4].AsUnsigned())
                : new H323ListenerTCP(ep, PIPSocket::Address(localIP),1720);
            if (!ep.StartListener(listener)) {
                SetTerminationValue(1);return;
            }
            event("READY");
        }
        std::string line;
        while (std::getline(std::cin,line)) {
            PString key;
            {
                std::lock_guard<std::mutex> hold(callLock);
                key = callToken;
            }
            H323Connection *c = ep.FindConnectionWithLock(key);
            if (!c) continue;
            if (line == "OK") c->AnsweringCall(H323Connection::AnswerCallNow);
            if (line == "DENY") c->AnsweringCall(H323Connection::AnswerCallDenied);
            if (line == "END") c->ClearCall();
            if (line == "SHARE") event(c->OpenH239Channel() ? "TOKEN_REQUESTED" : "NO_H239");
            if (line == "STOP") c->CloseH239Channel();
            c->Unlock();
        }
        ep.ClearAllCalls();
    }
};
PCREATE_PROCESS(Handler);
