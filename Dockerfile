FROM --platform=$BUILDPLATFORM golang:1.24 AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/app-versions-controller ./cmd/app-versions-controller

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app-versions-controller /app-versions-controller
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/app-versions-controller"]
