FROM debian:trixie-slim AS godot
ARG GODOT_VERSION=4.8-stable
ARG GODOT_SHA256=df6cc1aa1dab73ae61bfe9607a4cbcd8e9d8312f1c2792bc7234c2c3bb3b8893
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl unzip
RUN curl -fsSL --retry 10 --retry-all-errors --retry-delay 2 -C - -o /g.zip "https://github.com/godotengine/godot/releases/download/${GODOT_VERSION}/Godot_v${GODOT_VERSION}_linux.x86_64.zip" \
 && echo "${GODOT_SHA256}  /g.zip" | sha256sum -c - \
 && unzip -q /g.zip -d /g && mv /g/Godot* /godot && chmod +x /godot

FROM debian:trixie-slim AS runtime
RUN apt-get update && apt-get install -y --no-install-recommends libfontconfig1 ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=godot /godot /usr/local/bin/godot
RUN useradd --create-home --uid 10001 game

FROM runtime AS project
COPY --chown=game . /game
RUN sed -i 's/\r$//' /game/entrypoint.sh && chmod +x /game/entrypoint.sh && chown game /game
USER game
# Fails the build on a script error, which Godot alone only prints.
RUN godot --headless --path /game --import 2>&1 | tee /tmp/import.log && ! grep -E "SCRIPT ERROR|Parse Error" /tmp/import.log

# What runs in production: the server and nothing else.
FROM runtime AS server
COPY --from=project /game /game
USER game
EXPOSE 7777/udp
ENTRYPOINT ["/game/entrypoint.sh"]

# Test side: bots, traffic control, and a virtual screen for recordings.
FROM runtime AS lab
RUN apt-get update && apt-get install -y --no-install-recommends iproute2 xvfb xauth libgl1-mesa-dri libgl1 libegl1 libxcursor1 libxinerama1 libxrandr2 libxi6 libxkbcommon0 && rm -rf /var/lib/apt/lists/*
COPY --from=project /game /game
USER game
CMD ["sleep", "infinity"]
