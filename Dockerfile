# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.25 AS build
ARG TARGETOS
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum* ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w" -o /out/chatgpt-agent ./cmd/chatgpt-agent

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/chatgpt-agent /chatgpt-agent
EXPOSE 8080
ENTRYPOINT ["/chatgpt-agent", "serve"]
