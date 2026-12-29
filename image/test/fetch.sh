# Fetches Chrome into /chrome as the updater does, unless it is there.
set -eu
[ -x /chrome/current/opt/google/chrome/chrome ] && exit 0
r=/chrome/.fetch
rm -rf "$r"
mkdir -p "$r/state/lists/partial" "$r/cache/archives/partial" "$r/debs"
echo "deb [arch=$(dpkg --print-architecture) signed-by=/usr/share/keyrings/google-chrome.asc] https://dl.google.com/linux/chrome-stable/deb stable main" >"$r/list"
get() {
    apt-get -q -o Dir::State="$r/state" -o Dir::Cache="$r/cache" -o Dir::Etc::SourceList="$r/list" \
        -o Dir::Etc::SourceParts=- -o Dir::State::status=/var/lib/dpkg/status "$@"
}
get update
cd "$r/debs"
get download google-chrome-stable
version=$(dpkg-deb -f ./*.deb Version)
dpkg-deb -x ./*.deb "/chrome/$version"
ln -sfn "$version" /chrome/current
cd /chrome
rm -rf "$r"
