FROM debian:bookworm-slim AS build
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    build-essential pkg-config automake autoconf libtool libbcg729-dev \
    libavcodec-dev libavutil-dev libswresample-dev libspandsp-dev
WORKDIR /src
COPY build.sh codec.c ./
RUN --mount=type=secret,id=g7221 \
    if [ -f /run/secrets/g7221 ]; then export G7221_TARBALL=/run/secrets/g7221; fi && sh build.sh

FROM debian:bookworm-slim
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    libbcg729-0 libavcodec59 libavutil57 libswresample4 libspandsp2 ffmpeg ca-certificates \
    && rm -rf /var/lib/apt/lists/*
COPY --from=build /src/tayga-audio /usr/local/bin/
USER 65534:65534
RUN tayga-audio --probe
ENTRYPOINT ["/usr/local/bin/tayga-audio"]
