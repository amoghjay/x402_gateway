# The one-page pitch

`index.html` is a single self-contained page: the pitch, the recording, where the filter
has run, and what is built. It loads the recording from `demo.gif` beside it, which is
[`docs/assets/demo.gif`](../docs/assets/demo.gif).

```bash
site/build.sh          # writes site/dist/: index.html and demo.gif
open site/dist/index.html
```

`site/dist/` is what gets hosted. Any static host works; there is no build step beyond
the copy. Every number on the page comes from [`docs/results.md`](../docs/results.md):
change them there first.
