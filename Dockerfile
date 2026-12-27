FROM golang:1.25-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go prediction.go migrations.go index.html ./
COPY assets ./assets
COPY migrations ./migrations
COPY internal ./internal
RUN CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o /probe .

FROM alpine:3.22
RUN apk add --no-cache ca-certificates
COPY --from=build /probe /probe
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/probe"]
