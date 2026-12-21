#!/bin/sh
# gcloud 596.0.1, Google Cloud's CLI, run by the image's own Python.
set -eu
case $(apk --print-arch) in
aarch64) file=linux-arm; sum=e0fff126166fb79a68c069db7603c8614a934160ca2077330f822359b8323b00 ;;
x86_64) file=linux-x86_64; sum=75a98e5fd27078170a9ad33ff87a630d1248595cacf91b464a9c341b2213de61 ;;
*) echo "gcloud: no archive for $(apk --print-arch)" >&2; exit 1 ;;
esac
apk add --no-cache python3
wget -q -O /tmp/gcloud.tgz "https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-596.0.1-$file.tar.gz"
echo "$sum  /tmp/gcloud.tgz" | sha256sum -c -
tar -xzf /tmp/gcloud.tgz -C /opt
rm /tmp/gcloud.tgz
# The gateway lets no update check out.
printf '\n[component_manager]\ndisable_update_check = true\n' >> /opt/google-cloud-sdk/properties
ln -s /opt/google-cloud-sdk/bin/gcloud /usr/local/bin/gcloud
gcloud --version
# What that run kept, among it that this is no Compute Engine machine.
rm -rf /root/.config/gcloud
