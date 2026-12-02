package rtc

import (
	"net"
	"net/netip"

	"github.com/pion/webrtc/v4"
)

// ListenUDP shares an ICE socket across peer connections using the returned settings.
func ListenUDP(listen, publicIP string) (webrtc.SettingEngine, func() error, error) {
	var settings webrtc.SettingEngine
	addr, err := netip.ParseAddrPort(listen)
	if err != nil {
		return settings, nil, err
	}
	conn, err := net.ListenUDP("udp4", net.UDPAddrFromAddrPort(addr))
	if err != nil {
		return settings, nil, err
	}
	mux := webrtc.NewICEUDPMux(nil, conn)
	settings.SetICEUDPMux(mux)
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4})
	settings.SetIncludeLoopbackCandidate(addr.Addr().IsLoopback())
	if publicIP != "" {
		settings.SetNAT1To1IPs([]string{publicIP}, webrtc.ICECandidateTypeHost)
	}
	return settings, mux.Close, nil
}
