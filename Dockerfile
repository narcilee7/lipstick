# Host image. The state directory is a volume so credentials and memory
# stay on the machine that runs the container, not in the image.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/lipstick ./apps/cli

FROM debian:stable-slim
RUN apt-get update \
	&& apt-get install -y --no-install-recommends ca-certificates \
	&& rm -rf /var/lib/apt/lists/*
COPY --from=build /out/lipstick /usr/local/bin/lipstick
ENV LIPSTICK_STATE=/var/lib/lipstick
VOLUME /var/lib/lipstick
EXPOSE 8787
ENTRYPOINT ["lipstick"]
CMD ["serve", "--http-addr", "127.0.0.1:8787", "--agent", "/agent"]
