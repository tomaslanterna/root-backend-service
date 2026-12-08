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
# Importador semanal de eventos: lo corre el cron job de render.yaml con dockerCommand /import_events.
COPY --from=build /out/import_events /import_events
ENV PORT=8080
EXPOSE 8080
# CMD (no ENTRYPOINT) para que un cron job pueda correr otro binario de la imagen.
CMD ["/api"]
