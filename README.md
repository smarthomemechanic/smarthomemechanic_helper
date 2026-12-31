# Smart Home Mechanic helper

A small program that opens a Home Assistant at home to one support session through a Cloudflare Tunnel, and closes it again.

**Early prototype, development is paused.** Don't use it on a home you depend on. It has been tested on Linux with Home Assistant 2026.12.4, with a stand-in for the tunnel. It builds for Windows and macOS but hasn't been run there.

## What it does

1. Finds Home Assistant on the local network.
2. The owner signs in on Home Assistant's own page. The helper never sees the password.
3. After the owner types yes, it creates a temporary administrator, which Home Assistant accepts only from the local network, and starts the tunnel.
4. When the owner stops it, the time is up (an hour at most) or the tunnel ends, it closes the tunnel, deletes the temporary administrator and signs itself out.

If the helper crashes, the temporary administrator stays until the helper is started again. You can also delete "Smart Home Mechanic support" yourself under Settings > People > Users.

## Known limitations

- Support is an administrator and could create other accounts during the session. The helper doesn't notice them, so check Settings > People > Users afterwards.
- With `https://`, the helper accepts the first certificate it sees, because certificates at home often have another name. With `http://`, nothing is checked. Someone already on the home network could pose as Home Assistant and get the owner's sign-in to the helper.
- Home Assistant sees visitors from the tunnel as the computer the helper runs on. With the "trusted networks" login turned on, they might get in without a password. The helper doesn't check that a login such as Cloudflare Access protects the tunnel's address.

## Build and try it

- Build: `go build -o shm-helper .` (Windows: `GOOS=windows`, Mac: `GOOS=darwin GOARCH=arm64`)
- Without a tunnel: `./shm-helper -no-tunnel`, then open <http://127.0.0.1:18123>
- With a tunnel: `SHM_TUNNEL_TOKEN=... ./shm-helper -cloudflared /path/to/cloudflared`. The tunnel must point to `http://127.0.0.1:18123`, and its public address must be protected by a login such as Cloudflare Access.

The temporary account's name and password are shown on the screen for now.

## Tests

- `go test ./...`
- `python test/integration.py HELPER HASS CONFIG_DIR` runs the helper against a throwaway Home Assistant that it starts and restarts itself. It needs `aiohttp`.
