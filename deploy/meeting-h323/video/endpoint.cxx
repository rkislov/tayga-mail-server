// SPDX-License-Identifier: Apache-2.0
// One H.323 call per worker. H.225 and H.245 stay in H323Plus.
// RTP sockets, SIP transactions and the media policy live in bridge.py.
#include <ptlib.h>
#include <ptlib/pprocess.h>
#include <h323.h>
#include <h323pdu.h>
#include <h245.h>
#include <codec/opalplugin.h>
#include <mutex>
#include <sstream>
#include <iostream>

static std::mutex outLock, callLock;
static PString localIP, remoteIP, callToken;
static unsigned rtpBase;
static bool terminal;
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

class Media : public H323_ExternalRTPChannel {
    PCLASSINFO(Media, H323_ExternalRTPChannel);
    int slot;
public:
    Media(H323Connection &conn, const H323Capability &cap, Directions dir, unsigned id, int n)
        : H323_ExternalRTPChannel(conn, cap, dir, id, PIPSocket::Address(localIP), rtpBase+2*n), slot(n) {
        rtpPayloadType = (RTP_DataFrame::PayloadTypes)(n == 0 ? 0 : 95+n);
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
    Endpoint(const OpalVideoFormat &fmt) {
        DisableFastStart(true);
        DisableH245Tunneling(false);
        SetLocalUserName(terminal ? "Tayga-Test" : "Tayga");
        autoStartTransmitVideo = autoStartReceiveVideo = true;
        autoStartTransmitExtVideo = false;
        autoStartReceiveExtVideo = terminal;
        SetInitialBandwidth(60000);
        SetCapability(0,0,new H323_G711Capability(H323_G711Capability::muLaw));
        auto avc = new AVC; avc->GetWritableMediaFormat() = fmt;
        SetCapability(0,1,avc);
        auto slides = new H323CodecExtendedVideoCapability;
        slides->AddCapability(avc);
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

class Handler : public PProcess {
    PCLASSINFO(Handler, PProcess);
public:
    Handler() : PProcess("Tayga","H323Video",1,0,ReleaseCode,1) {}
    void Main() override {
        PArgList &args = GetArguments();
        if (args.GetCount()!=4) { SetTerminationValue(64); return; }
        if (getenv("H323_TEST_TRACE")) PTrace::Initialise(5,NULL,PTrace::FileAndLine);
        localIP = args[0];
        remoteIP = args[1];
        rtpBase = args[2].AsUnsigned();
        terminal = args[3] != "listen";
        OpalVideoFormat video("Tayga-H.264",(RTP_DataFrame::PayloadTypes)96,1280,720,30,2048000);
        const char *profile = getenv("TAYGA_H323_PROFILE");
        profileMask = profile && std::string(profile) == "high" ? 8 : 64;
        parameter(video,"Generic Parameter 41",41,profileMask,true);
        parameter(video,"Generic Parameter 42",42,71,false);
        video.AddOption(new OpalMediaOptionString(PLUGINCODEC_MEDIA_PACKETIZATION,true,
                         OpalPluginCodec_Identifer_H264_NonInterleaved));
        Endpoint ep(video);
        if (terminal) {
            if (!ep.MakeCall(args[3] + "@" + remoteIP + ":1720",callToken)) { event("END");return; }
        } else {
            if (!ep.StartListener(new H323ListenerTCP(ep,PIPSocket::Address(localIP),1720))) {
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
