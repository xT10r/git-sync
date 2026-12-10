# syntax=docker/dockerfile:1
ARG GO_VERSION=1.27.5
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION} AS builder
WORKDIR /src
COPY src/go.mod src/go.sum ./
RUN go mod download

# Public RSA root from the official Gosuslugi distribution; see certs/README.md.
COPY certs/russian-trusted-root-ca.crt /usr/local/share/ca-certificates/russian-trusted-root-ca.crt
RUN echo 'aa800ef345422d6158c6fafe1c06c429dbda21c3df4bb1ccb45a920ec1111399  /usr/local/share/ca-certificates/russian-trusted-root-ca.crt' | sha256sum -c - \
    && update-ca-certificates \
    && openssl verify -CAfile /etc/ssl/certs/ca-certificates.crt /usr/local/share/ca-certificates/russian-trusted-root-ca.crt
COPY src/ ./
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath -ldflags='-s -w' -o /out/git-sync ./cmd/ \
    && mkdir -p /out/root

FROM scratch
COPY LICENSE NOTICE /licenses/
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/git-sync /app/git-sync
COPY --from=builder --chown=65532:65532 /out/root /git
ENV GITSYNC_LOCAL_PATH=/git \
    GITSYNC_REPOSITORY_BRANCH=main \
    GITSYNC_INTERVAL=30s \
    GITSYNC_TIMEOUT=2m \
    GITSYNC_HTTP_SERVER_ADDR=""
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/app/git-sync"]
