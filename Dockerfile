FROM golang:1.26.11 AS builder

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download github.com/coder/websocket github.com/google/uuid github.com/sugarme/tokenizer github.com/yalue/onnxruntime_go golang.org/x/sys modernc.org/sqlite

COPY . .
RUN CGO_ENABLED=1 go build -trimpath -buildvcs=false -tags netgo,osusergo -ldflags="-s -w -linkmode external" -o bin/amux ./cmd \
    && mkdir -p /out/data \
    && cat LICENSE packaging/third-party-licenses.txt > /out/LICENSE \
    && chmod 0700 /out/data \
    && chown 65532:65532 /out/data \
    && packaging/collect-linux-runtime.sh bin/amux /out/rootfs \
    && mkdir -p /out/rootfs/tmp \
    && chmod 1777 /out/rootfs/tmp

FROM scratch

COPY --from=builder --chown=65532:65532 /src/bin/amux /usr/local/bin/amux
COPY --from=builder --chown=65532:65532 /out/data /data
COPY --from=builder /out/rootfs/ /
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/LICENSE /usr/share/licenses/amux/LICENSE
COPY deploy/amux-server.yml /etc/amux/amux-server.yml

USER 65532:65532
WORKDIR /data
ENV HOME=/data TMPDIR=/tmp
VOLUME ["/data"]

ENTRYPOINT ["/usr/local/bin/amux"]
CMD ["server", "--config", "/etc/amux/amux-server.yml"]
