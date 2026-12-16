FROM golang:1.27.5-bookworm
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
    libgl1-mesa-dev libwayland-dev libxkbcommon-dev xorg-dev libgl1-mesa-dri xvfb xauth xdotool rpm && rm -rf /var/lib/apt/lists/*
WORKDIR /src
