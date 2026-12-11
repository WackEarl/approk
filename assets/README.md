# approk brand assets

The logo is the wordmark "approk": "appr" in grey and a handwritten green "ok".

| File | Use |
| --- | --- |
| `logo.svg` / `logo-dark.svg` | Wordmark for light / dark backgrounds |
| `banner.svg` / `banner-dark.svg` | 1280×320 banner with the logo for light / dark backgrounds (transparent) |
| `icon.svg` | Square icon, the green "ok" on a transparent background; source of the favicons (same file as [`internal/server/static/icon.svg`](../internal/server/static/icon.svg)) |
| `favicon-16.png` … `favicon-512.png` | Raster icon sizes 16, 32, 48, 180, 192 and 512 (transparent) |
| `social-preview.svg` / `social-preview.png` | 1280×640 image for the social preview of the GitHub repository (Settings → Social preview), light background |

The icons of the web app and the installed PWA (favicon, Apple touch icon, 192 and 512 pixel app icons, maskable icon) are served from [`internal/server/static/`](../internal/server/static/). [`contrib/make-icons.sh`](../contrib/make-icons.sh) renders them and the PNG files in this folder from the SVG sources; run it after changing an SVG and commit the results.

Screenshots and the animated demo of the web UI are in [`docs/assets/`](../docs/assets/).

## Colours

| Element | Light | Dark |
| --- | --- | --- |
| "ok" | `#28af45` | `#28af45` |
| "appr" | `#565658` | `#e6e6e6` |
| Tagline (social preview only) | `#57606a` | `#b1b7bf` |

Contrast against the GitHub backgrounds `#ffffff` (light) and `#0d1117` (dark):

- Green `#28af45`: 2.87:1 on `#ffffff`, 6.59:1 on `#0d1117`. It is a graphical logo element, not text.
- Grey `#565658` on `#ffffff`: 7.32:1; `#e6e6e6` on `#0d1117`: 15.16:1.
- Tagline of the social preview `#57606a` on `#ffffff`: 6.39:1; `#b1b7bf` on `#0d1117`: 9.37:1.

## Fonts and licences

The tagline of the social preview image is set in **Inter Medium** and converted to vector paths; no font files are embedded or distributed. Inter: Copyright 2016 The Inter Project Authors (https://github.com/rsms/inter), [SIL Open Font License 1.1](https://openfontlicense.org).

The brand assets themselves are covered by the repository's [MIT license](../LICENSE).
