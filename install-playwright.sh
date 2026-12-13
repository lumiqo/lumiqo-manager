#!/bin/bash
set -euo pipefail
umask 022

# check RELEASE LAUNCH: the CLI reports the locked version and the release's
# module shim loads the managed package with its Chromium present. With LAUNCH
# set to true it also starts headless Chromium and renders a page.
check() (
    release=$1
    launch=$2
    scratch=$(mktemp -d)
    trap 'rm -rf -- "$scratch"' EXIT
    runner=()
    if [[ $EUID == 0 ]]; then
        chown -- "$service_user" "$scratch"
        runner=(/usr/sbin/runuser -u "$service_user" --)
    fi
    cd "$scratch"
    clean=(/usr/bin/timeout -k 5s 60s /usr/bin/env -i "HOME=$scratch" "XDG_CACHE_HOME=$scratch"
        "XDG_CONFIG_HOME=$scratch" "TMPDIR=$scratch" "NODE_PATH=$release/lib/node"
        PATH=/usr/bin:/bin LANG=C.UTF-8)
    [[ $("${runner[@]}" "${clean[@]}" "$release/bin/playwright" --version) == "Version $expected" ]]
    "${runner[@]}" "${clean[@]}" "$release/bin/node" -e '
const fs = require("fs");
const playwright = require("playwright");
const expected = process.argv[1], launch = process.argv[2] === "true";
const resolved = fs.realpathSync(require.resolve("playwright"));
if (!resolved.startsWith(fs.realpathSync(process.argv[3]) + "/"))
    throw new Error("playwright resolved outside the managed release: " + resolved);
if (require(process.argv[3] + "/node_modules/playwright/package.json").version !== expected)
    throw new Error("playwright module does not match " + expected);
if (!fs.existsSync(playwright.chromium.executablePath()))
    throw new Error("managed Chromium is missing");
if (launch) (async () => {
    const browser = await playwright.chromium.launch();
    try {
        const page = await browser.newPage();
        await page.setContent("<title>ok</title><p>managed</p>");
        if (await page.title() !== "ok" || await page.textContent("p") !== "managed")
            throw new Error("Chromium did not render the smoke page");
    } finally {
        await browser.close();
    }
})().catch(error => { console.error(error); process.exit(1); });
' "$expected" "$launch" "$release"
)

if [[ $1 == --check ]]; then
    expected=$3
    service_user=$4
    check "$2" false
    exit
fi

root=$1
inputs=$2
revision=$3
destination=$4
runtime_bin=$5
expected=$6
service_user=$7
target="$root/current/bin/playwright"

if [[ -e $destination || -L $destination ]]; then
    if [[ ! -L $destination || $(readlink -- "$destination") != "$target" ]]; then
        echo "Cannot publish playwright: move the unmanaged entry at $destination aside and retry" >&2
        exit 1
    fi
fi

node_version=$("$runtime_bin/node" --version)
if [[ $node_version != v24.* ]]; then
    echo "playwright requires Manager's Node.js 24 runtime" >&2
    exit 1
fi

for dir in "$root" "$root/versions"; do
    if [[ ! -e $dir && ! -L $dir ]]; then
        mkdir -- "$dir"
    fi
    if [[ -L $dir || ! -O $dir ]] || (( (8#$(stat -c %a -- "$dir") & 8#22) != 0 )); then
        echo "Unsafe playwright payload directory: $dir" >&2
        exit 1
    fi
done
staging=$(mktemp -d "$root/.setup-XXXXXX")
release=
created_link=false
cleanup() {
    # Once current points at the release, leave it and its entry point intact.
    if [[ -n $release && $(readlink -- "$root/current" 2>/dev/null) != "versions/${release##*/}" ]]; then
        if [[ $created_link == true && $(readlink -- "$destination" 2>/dev/null) == "$target" ]]; then
            rm -f -- "$destination"
        fi
        rm -rf -- "$release"
    fi
    rm -rf -- "$staging"
}
trap cleanup EXIT

# Keep the final path stable: browsers and the module shim are resolved from it.
release=$(mktemp -d "$root/versions/$revision-XXXXXX")
chmod 0755 "$release"
mkdir -p -- "$release/bin" "$release/lib/node/playwright" "$staging/home"
cp -- "$inputs/package.json" "$inputs/package-lock.json" "$release/"
chmod 0644 "$release/package.json" "$release/package-lock.json"
cd "$release"
npm_env=(env "HOME=$staging/home" "PATH=$runtime_bin:/usr/bin:/bin")
"${npm_env[@]}" /usr/bin/timeout -k 10s 5m "$runtime_bin/npm" ci \
    --ignore-scripts --engine-strict --no-audit --no-fund --no-update-notifier --omit=dev \
    --userconfig="$staging/user.npmrc" --globalconfig="$staging/global.npmrc" --registry=https://registry.npmjs.org

# Run on the shared runtime so the release follows environment updates.
ln -s -- "$runtime_bin/node" "$release/bin/node"
cli=("$release/bin/node" "$release/node_modules/playwright/cli.js")
browser_env=(env "HOME=$staging/home" "PATH=/usr/sbin:/usr/bin:/sbin:/bin" "PLAYWRIGHT_BROWSERS_PATH=$release/browsers"
    PLAYWRIGHT_SKIP_BROWSER_GC=1 DEBIAN_FRONTEND=noninteractive LANG=C.UTF-8)

# Chromium needs shared libraries from apt. Playwright simulates the install to
# list what is missing and installs only when something is.
if ! "${browser_env[@]}" "${cli[@]}" install-deps --dry-run chromium; then
    if [[ $EUID != 0 ]]; then
        echo "Chromium system dependencies are missing; run reconcile with sudo" >&2
        exit 1
    fi
    "${browser_env[@]}" /usr/bin/timeout -k 10s 15m "${cli[@]}" install-deps chromium
fi
# Playwright downloads the Chromium and headless shell builds that this exact
# package release pins, from its own CDN over HTTPS.
"${browser_env[@]}" /usr/bin/timeout -k 10s 15m "${cli[@]}" install chromium
chmod -R a+rX -- "$release/browsers"

# Node.js searches <prefix>/lib/node after node_modules directories, so the
# environment links that folder here and require("playwright") works from any
# directory. The shim selects the bundled browsers unless the caller chose a
# browser directory, and does not affect project-local Playwright installs.
cat > "$release/lib/node/playwright/package.json" <<'JSON'
{
  "name": "playwright",
  "private": true,
  "main": "index.js"
}
JSON
cat > "$release/lib/node/playwright/index.js" <<'JS'
"use strict";
const path = require("path");
const release = path.resolve(__dirname, "../../..");
if (!process.env.PLAYWRIGHT_BROWSERS_PATH)
    process.env.PLAYWRIGHT_BROWSERS_PATH = path.join(release, "browsers");
module.exports = require(path.join(release, "node_modules/playwright"));
JS

{
    printf '#!/bin/bash\n'
    printf 'release=%q\n' "$release"
    cat <<'WRAPPER'
export PLAYWRIGHT_BROWSERS_PATH=${PLAYWRIGHT_BROWSERS_PATH:-$release/browsers}
exec "$release/bin/node" "$release/node_modules/playwright/cli.js" "$@"
WRAPPER
} > "$release/bin/playwright"
chmod 0755 "$release/bin/playwright"
check "$release" true
touch "$release/.complete"
ln -s -- "versions/${release##*/}" "$staging/current"
# ln without replacement is the last line of defense against a concurrent
# unmanaged installation when creating the system entry point.
if [[ ! -L $destination || $(readlink -- "$destination") != "$target" ]]; then
    ln -sT -- "$target" "$destination"
    created_link=true
fi
mv -Tf -- "$staging/current" "$root/current"
