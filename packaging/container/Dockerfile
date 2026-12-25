FROM golang:1.27.3 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -buildvcs=false -trimpath -ldflags="-s -w" -o /clouddeck .
FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates && rm -rf /var/lib/apt/lists/* && useradd --uid 10001 --create-home clouddeck && mkdir /data && chown clouddeck:clouddeck /data
COPY --from=build /clouddeck /usr/local/bin/clouddeck
USER 10001
ENTRYPOINT ["clouddeck","-server","-data-dir","/data"]
CMD ["-addr","127.0.0.1:18515"]
