# Celestia devnet bridge image

This image packages a `celestia bridge` service for the single-validator devnet image from `celestia-app` (`ghcr.io/celestiaorg/celestia-devnet-validator:<app-tag>`).

The public image is `ghcr.io/celestiaorg/celestia-devnet-bridge:<celestia-node-tag>`. It is built for `linux/amd64` and `linux/arm64` when a `v*` tag is pushed in this repository. Architecture-specific tags use `<celestia-node-tag>-amd64` and `<celestia-node-tag>-arm64`.

Use the image as the bridge service alongside the compatible validator image from `celestia-app`. The bridge reads `node-0` from `/credentials` and uses `CORE_HOST`, `CORE_RPC_PORT`, and `CORE_GRPC_PORT` to connect to the validator. Mount persistent storage at `/data/bridge`.

`/credentials` contains `node-0` through `node-9` and `validator-0` `.key` (password `password`), `.plaintext-key`, and `.addr` files, plus `validator-0.valaddr`. These are disposable devnet credentials only.

`bridge.sh` and `health.sh` are the image entrypoint and health check. `APP_VERSION=<app-tag> bash docker/devnet/smoke.sh` runs a locally built `celestia-devnet-bridge:local` against that validator image; CI pins `APP_VERSION` in `.github/workflows/devnet.yml`. Publication can be rerun from **Actions → devnet → Run workflow** for an existing node release tag that contains `docker/devnet`; older tags are rejected.
