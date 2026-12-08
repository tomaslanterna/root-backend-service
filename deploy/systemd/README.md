# Importador de eventos en la EC2 (systemd)

`cmd/import_events` corre en la EC2 de producción (`perito-app-backend-service`) con un timer de systemd:
**lunes y jueves a las 06:00 de Uruguay**. Usa la misma carpeta y el mismo `.env` que la API.

## Instalar (una vez)

En el server, con `main` actualizado:

```sh
cd /home/ubuntu/root-backend-service
git pull
go build -o bin/import_events ./cmd/import_events
sudo cp deploy/systemd/root-import-events.service deploy/systemd/root-import-events.timer /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now root-import-events.timer
systemctl list-timers root-import-events.timer   # muestra la próxima corrida
```

Si la API toma sus variables de un `EnvironmentFile=` de su unidad de systemd y no del `.env` de la carpeta,
copiar esa misma línea en `[Service]` de `root-import-events.service`.

## Probar una corrida ya

```sh
sudo systemctl start root-import-events.service   # espera a que termine
journalctl -u root-import-events -n 200 --no-pager
```

Para probar sin escribir nada: `cd /home/ubuntu/root-backend-service && ./bin/import_events --dry-run`.

## Actualizar

Al desplegar (`git pull` + build de la API), recompilar también el importador:

```sh
go build -o bin/import_events ./cmd/import_events
```

El timer toma el binario nuevo en la próxima corrida; no hace falta reiniciar nada.

## Ver resultados

- `systemctl status root-import-events.service`: la última corrida. Termina en `failed` (código 1) si falló una
  fuente, una búsqueda, una subida o un INSERT; el detalle está al final del log.
- `journalctl -u root-import-events --since "last monday"`: eventos creados (✔) y omitidos (✖) con el motivo.

## Cambiar el horario

Editar `OnCalendar=` en `/etc/systemd/system/root-import-events.timer` (y acá), y después
`sudo systemctl daemon-reload`. Para verificar la expresión:
`systemd-analyze calendar "Mon,Thu *-*-* 06:00:00 America/Montevideo"`.
