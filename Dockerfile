# Texecom Simple Protocol -> MQTT (docs/alarm-bridge.md). Built on the lab VM by Komodo (run_build).
FROM python:3.13.18-alpine3.24
RUN adduser -D -H app
WORKDIR /app
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY texecom_mqtt ./texecom_mqtt
USER app
ENV PYTHONUNBUFFERED=1
CMD ["python", "-m", "texecom_mqtt.service"]
