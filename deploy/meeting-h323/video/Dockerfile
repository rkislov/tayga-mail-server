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

FROM debian:bookworm-slim AS runtime
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    python3 libexpat1 libstdc++6 && rm -rf /var/lib/apt/lists/*
COPY --from=build /usr/local/bin/tayga-h323-video /usr/local/bin/
WORKDIR /work
COPY bridge.py floor.py ./
USER 65534:65534
ENTRYPOINT ["python3", "-Bu", "/work/bridge.py"]

FROM runtime AS check
USER root
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    ffmpeg && rm -rf /var/lib/apt/lists/*
COPY test_call.py ./
USER 65534:65534
ENTRYPOINT ["python3", "-Bu", "/work/test_call.py"]

FROM runtime AS final
