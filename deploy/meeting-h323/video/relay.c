// SPDX-License-Identifier: Apache-2.0
// Called by the H.323 line's event loop only while both endpoints are
// negotiated. No listeners, timers, route state or threads of its own.
#include <arpa/inet.h>
#include <errno.h>
#include <stdint.h>
#include <sys/socket.h>
#include <poll.h>

int tayga_forward_rtp(int rx, int tx, const char *from_ip, int from_port,
                      const char *to_ip, int to_port, int from_pt, int to_pt) {
    struct sockaddr_in from = { .sin_family = AF_INET };
    struct sockaddr_in to = { .sin_family = AF_INET };
    if (from_port < 1 || from_port > 65535 || to_port < 1 || to_port > 65535 ||
        from_pt < 0 || from_pt > 127 || to_pt < 0 || to_pt > 127 ||
        inet_pton(AF_INET, from_ip, &from.sin_addr) != 1 ||
        inet_pton(AF_INET, to_ip, &to.sin_addr) != 1)
        return -EINVAL;
    from.sin_port = htons((uint16_t)from_port);
    to.sin_port = htons((uint16_t)to_port);

    // Bound a burst so voice, signaling, floor changes and teardown get
    // serviced between video batches. MSG_TRUNC gives the full size on Linux.
    unsigned char buf[8192];
    int sent = 0;
    for (int i = 0; i < 64; ++i) {
        struct sockaddr_in peer;
        socklen_t len = sizeof(peer);
        ssize_t size = recvfrom(rx, buf, sizeof(buf), MSG_DONTWAIT | MSG_TRUNC,
                                (struct sockaddr *)&peer, &len);
        if (size < 0) {
            if (errno == EAGAIN || errno == EWOULDBLOCK) break;
            if (errno == EINTR) continue;
            return -errno;
        }
        if (len != sizeof(peer) || peer.sin_family != AF_INET ||
            peer.sin_addr.s_addr != from.sin_addr.s_addr ||
            peer.sin_port != from.sin_port || size <= 12 || size > (ssize_t)sizeof(buf) ||
            buf[0] >> 6 != 2 || (buf[1] & 127) != from_pt)
            continue;
        buf[1] = (uint8_t)((buf[1] & 128) | to_pt);
        ssize_t n = sendto(tx, buf, (size_t)size, MSG_DONTWAIT,
                           (const struct sockaddr *)&to, sizeof(to));
        if (n < 0) {
            if (errno == EAGAIN || errno == EWOULDBLOCK || errno == ENOBUFS || errno == EINTR)
                continue;
            return -errno;
        }
        ++sent;
    }
    return sent;
}

// Called from one blocking ctypes call per established voice circuit.
// No Python interpreter lock, video burst or signaling dispatch is needed
// for a voice packet. The caller owns all descriptors. Closing the pipe's
// write end stops both directions before either UDP socket is reused.
int tayga_voice_loop(int stop, int terminal, int gateway,
                     const char *peer, int rx_port, int rx_pt,
                     int tx_port, int tx_pt, const char *local,
                     int gw_port, int gw_pt) {
    struct pollfd fds[] = {
        { .fd = stop, .events = POLLIN },
        { .fd = terminal, .events = POLLIN },
        { .fd = gateway, .events = POLLIN }
    };
    if (stop < 0 || terminal < 0 || gateway < 0)
        return -EINVAL;
    for (;;) {
        int n = poll(fds, 3, -1);
        if (n < 0) {
            if (errno == EINTR) continue;
            return -errno;
        }
        if (fds[0].revents) return 0;
        if ((fds[1].revents | fds[2].revents) & (POLLERR | POLLHUP | POLLNVAL))
            return -EIO;
        if (fds[1].revents & POLLIN) {
            int r = tayga_forward_rtp(terminal, gateway, peer, rx_port,
                                      local, gw_port, rx_pt, gw_pt);
            if (r < 0) return r;
        }
        if (fds[2].revents & POLLIN) {
            int r = tayga_forward_rtp(gateway, terminal, local, gw_port,
                                      peer, tx_port, gw_pt, tx_pt);
            if (r < 0) return r;
        }
    }
}
