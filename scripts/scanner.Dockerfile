FROM clamav/clamav@sha256:6499b2b67d8f64e00fd994aa21d6967219f8e161b2bec0aaed091f4d7d0925f8
RUN apk add --no-cache qpdf=12.4.2-r0 util-linux=2.42.4-r3
USER 1000:1000
