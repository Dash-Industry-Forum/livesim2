# C2PA per-segment test fixtures

`c2patool/{ed25519,ps256}/A48/` holds the `testpic_2s` `A48` init segment and three media segments
from `../../c2pavsi/testdata/A48/raw`, signed by c2patool with the per-segment C2PA Manifest Box
method. The tests verify them, so this package reads what the reference implementation writes.

The signer is `c2patool live-video-sign` from c2pa-rs with the experimental live video support:
[contentauth/c2pa-rs#2631](https://github.com/contentauth/c2pa-rs/pull/2631) at `75ec57b5`, merged
with mrappard's open fix PRs #2863–#2870, #2879–#2882, #2888, #2889, #2906, #2913 and #2980 (all
but #2907). That build is branch `livesim2-interop` (`a4ba7ec6`) of
[Eyevinn/c2pa-rs](https://github.com/Eyevinn/c2pa-rs/tree/livesim2-interop). Build it with:

```
cargo build --release -p c2patool --features unstable_live_video
```

The claims are signed with c2pa-rs's public **test** credentials (`sdk/tests/fixtures/certs`,
signer and intermediate certificates in `x5chain`). The PS256 certificate's key has the
RSASSA-PSS algorithm identifier, which `crypto/x509` doesn't parse, so it also covers that case.
The manifest definition was:

```json
{
  "alg": "ed25519",
  "private_key": "<c2pa-rs>/sdk/tests/fixtures/certs/ed25519.pem",
  "sign_cert": "<c2pa-rs>/sdk/tests/fixtures/certs/ed25519.pub",
  "claim_generator_info": [{"name": "livesim2-reference-c2patool", "version": "0.1"}],
  "assertions": [
    {"label": "c2pa.actions.v2", "data": {"actions": [{"action": "c2pa.created",
      "digitalSourceType": "http://cv.iptc.org/newscodes/digitalsourcetype/algorithmicMedia"}]}},
    {"label": "c2pa.livevideo.segment", "data": {"streamId": "livesim2-testpic_2s"}}
  ]
}
```

with `ps256` in place of `ed25519` for the other set, and the command:

```
c2patool ../../c2pavsi/testdata/A48/raw live-video-sign --segments_glob '[0-9]*.m4s' \
  --init init.mp4 -o c2patool/ed25519/A48 -m manifest-ed25519.json
```

c2patool numbers the segments from 1 in `sequenceNumber`, and its manifests carry about 1 kB of
zero padding in the claim signature's unprotected header.

## The other direction

To check this package's output with c2patool, write signed streams for every algorithm, with the
test root as a trust list, and validate them:

```
C2PASEG_OUT=/tmp/c2paseg go test ./pkg/c2paseg -run TestInteropOutput
c2patool --settings /tmp/c2paseg/c2pa.toml /tmp/c2paseg/ed25519/V300/init.mp4 live-video --segments_glob '[0-9]*.m4s'
```

c2patool reports the Ed25519, ES256 and PS256 streams `Trusted`.

`C2PASEG_EXTERNAL=<dir> go test ./pkg/c2paseg -run TestExternalSegments -v` verifies the `.mp4`
and `.m4s` files of another signer, one by one, and logs what it finds.
