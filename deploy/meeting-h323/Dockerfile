# Isolated ingress, no published ports. Share the gateway network namespace.
FROM alpine:3.24 AS addon
RUN apk add --no-cache ca-certificates asterisk-dev=22.9.0-r0 gcc musl-dev jansson-dev libxml2-dev
WORKDIR /build
COPY build-module.sh ./
RUN sh build-module.sh

FROM alpine:3.24 AS runtime
RUN apk add --no-cache asterisk=22.9.0-r0
COPY --from=addon /build/chan_ooh323.so /usr/lib/asterisk/modules/
WORKDIR /work
COPY configure.sh start.sh ./
USER asterisk
ENTRYPOINT ["sh", "/work/start.sh"]

FROM runtime AS check
USER root
RUN apk add --no-cache python3
COPY test_call.py ./
USER asterisk
ENTRYPOINT ["python3", "-Bu", "/work/test_call.py"]

FROM runtime AS final
