# Imagen del backend (la usa el ambiente de pruebas en Render; sirve igual para producción).
# Build estático (sin CGO): lib/pq y el resto de las dependencias son Go puro.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/api ./cmd/api \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/import_events ./cmd/import_events

# distroless/static trae certificados CA (S3, Gemini, Google, Apple) y corre sin root.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/api /api
# Importador de eventos (cmd/import_events), por si se corre desde la imagen: docker run <imagen> /import_events.
# En producción lo corre un timer de systemd en la EC2 (deploy/systemd/).
COPY --from=build /out/import_events /import_events
ENV PORT=8080
EXPOSE 8080
# CMD (no ENTRYPOINT) para poder correr otro binario de la imagen.
CMD ["/api"]
