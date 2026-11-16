FROM debian:trixie-slim@sha256:a72b4433de1cf7d6bae0c4cee74d0547f58601a643b3375f070c51600d63b6b2 AS base
ARG AO_SESSION_ID
ARG AO_PROJECT_ID
LABEL ao.session=${AO_SESSION_ID} ao.project=${AO_PROJECT_ID}
RUN rm /etc/apt/sources.list.d/debian.sources \
    && printf '%s\n' \
      'deb [check-valid-until=no] http://snapshot.debian.org/archive/debian/20261116T000000Z trixie main' \
      'deb [check-valid-until=no] http://snapshot.debian.org/archive/debian-security/20261116T000000Z trixie-security main' \
      > /etc/apt/sources.list \
    && apt-get update \
    && apt-get install -y --no-install-recommends \
      python3=3.13.5-1 python3-venv=3.13.5-1 ca-certificates \
      libpango-1.0-0=1.56.3-1 libpangoft2-1.0-0=1.56.3-1 \
      libharfbuzz0b=10.2.0-1+deb13u1 libharfbuzz-subset0=10.2.0-1+deb13u1 \
      libfontconfig1=2.15.0-2.3 libfreetype6=2.13.3+dfsg-1+deb13u1 libffi8=3.4.8-2 \
    && rm -rf /var/lib/apt/lists/* \
    && python3 -m venv /opt/renderer/venv
COPY native-packages.lock /tmp/expected-native-packages
RUN dpkg-query -W -f='${Package}\t${Version}\n' | cmp - /tmp/expected-native-packages \
    && rm /tmp/expected-native-packages
ENV PATH="/opt/renderer/venv/bin:${PATH}" \
    PYTHONPATH=/opt/renderer/src \
    PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    LANG=C.UTF-8 \
    TZ=Asia/Kolkata
WORKDIR /opt/renderer
COPY requirements.lock .
RUN python -m pip install --no-cache-dir --require-hashes --only-binary=:all: -r requirements.lock

FROM base AS runtime
COPY src/ src/
USER 65532:65532
ENTRYPOINT ["python", "-m", "lawyerbano_renderer"]

FROM base AS verification
COPY requirements-dev.lock .
RUN python -m pip install --no-cache-dir --require-hashes --only-binary=:all: -r requirements-dev.lock
COPY src/ src/
COPY tests/ tests/
USER 65532:65532
ENTRYPOINT ["python", "-m", "pytest", "-p", "no:cacheprovider", "-q", "tests"]
