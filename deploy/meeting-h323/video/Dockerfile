# Isolated video profile. Use the same network namespace as tayga-gateway.
FROM debian:bookworm-slim AS build
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    build-essential pkg-config flex bison libexpat1-dev curl ca-certificates
WORKDIR /build
ARG JOBS=3
COPY build-stack.sh ./
RUN sh build-stack.sh
COPY Makefile endpoint.cxx ./endpoint/
COPY build-endpoint.sh ./
RUN sh build-endpoint.sh

COPY relay.c ./
RUN cc -std=c11 -O3 -Wall -Wextra -Werror -fPIC -shared -Wl,-z,relro,-z,now -o /usr/local/lib/tayga-rtp.so relay.c

FROM debian:bookworm-slim AS base
COPY --from=build /usr/local/lib/tayga-rtp.so /usr/local/lib/
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    python3 libexpat1 libstdc++6 && rm -rf /var/lib/apt/lists/*
WORKDIR /work

FROM base AS check
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    ffmpeg && rm -rf /var/lib/apt/lists/*
COPY --from=build /usr/local/bin/tayga-h323-video /usr/local/bin/
COPY bridge.py floor.py pool.py dial.py test_call.py test_pool.py test_dial.py test_hd.py test_relay.py ./
USER 65534:65534
ENTRYPOINT ["python3", "-Bu", "/work/test_call.py"]

FROM base AS runtime
COPY --from=build /usr/local/bin/tayga-h323-video /usr/local/bin/
COPY bridge.py floor.py pool.py dial.py ./
USER 65534:65534
ENTRYPOINT ["python3", "-Bu", "/work/bridge.py"]

FROM runtime AS final
