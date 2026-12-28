# Changelog

## [0.9.0](https://github.com/nifty-bytes/app-versions-controller/compare/app-versions-controller-v0.8.0...app-versions-controller-v0.9.0) (2026-12-28)


### Features

* generate and rotate the secrets a blueprint declares ([3500887](https://github.com/nifty-bytes/app-versions-controller/commit/3500887c5643b65700e5683210cf1f8df77aac76))


### Bug Fixes

* only generate secrets that can be replaced ([b1d45d0](https://github.com/nifty-bytes/app-versions-controller/commit/b1d45d09b0a5c6b49294fd1c2593ae1acc5dd401))

## [0.8.0](https://github.com/nifty-bytes/app-versions-controller/compare/app-versions-controller-v0.7.1...app-versions-controller-v0.8.0) (2026-12-22)


### Features

* **deploy:** send the components map to schema-controller ([66c3555](https://github.com/nifty-bytes/app-versions-controller/commit/66c3555e531720dba8eaee418c7ca9d482b74d46))
* **deploy:** send the components map to schema-controller ([5967266](https://github.com/nifty-bytes/app-versions-controller/commit/5967266881981d61ad21590784f5591dae8a1b31))

## [0.7.1](https://github.com/nifty-bytes/app-versions-controller/compare/app-versions-controller-v0.7.0...app-versions-controller-v0.7.1) (2026-12-12)


### Bug Fixes

* hosts on extra domains follow the -internal naming rule ([141a4a6](https://github.com/nifty-bytes/app-versions-controller/commit/141a4a6d257062912c704491821213b3673bdad2))
* hosts on extra domains follow the -internal naming rule ([eec7a19](https://github.com/nifty-bytes/app-versions-controller/commit/eec7a19825b23500b63ed384d19d2af6980ccb30))

## [0.7.0](https://github.com/nifty-bytes/app-versions-controller/compare/app-versions-controller-v0.6.0...app-versions-controller-v0.7.0) (2026-12-12)


### Features

* per-app extra ingress domains (limits.apps.&lt;app&gt;.domains) ([7730e75](https://github.com/nifty-bytes/app-versions-controller/commit/7730e75dcb91e02d048cbb85d5857055f110f407))

## [0.6.0](https://github.com/nifty-bytes/app-versions-controller/compare/app-versions-controller-v0.5.0...app-versions-controller-v0.6.0) (2026-12-11)


### Features

* **deploy:** apply the database schema with schema-controller before deploying ([bb39646](https://github.com/nifty-bytes/app-versions-controller/commit/bb3964682d6e8cb18571e5e92577bf282128b022))
* **deploy:** apply the database schema with schema-controller before deploying ([702793f](https://github.com/nifty-bytes/app-versions-controller/commit/702793f77a19bb00a533373160cc1eab0c401377))

## [0.5.0](https://github.com/nifty-bytes/app-versions-controller/compare/app-versions-controller-v0.4.0...app-versions-controller-v0.5.0) (2026-12-10)


### Features

* **workflows:** post a deploy note after each deploy ([3e33b42](https://github.com/nifty-bytes/app-versions-controller/commit/3e33b4275c3e1804b84e4a0ff254c5e2bef24475))
* **workflows:** post a deploy note through go-agent after each deploy ([88d0431](https://github.com/nifty-bytes/app-versions-controller/commit/88d04313026931b70405020b759e9d55a34f6b18))

## [0.4.0](https://github.com/nifty-bytes/app-versions-controller/compare/app-versions-controller-v0.3.0...app-versions-controller-v0.4.0) (2026-12-10)


### Features

* ingress access levels (public, protected via -internal hosts) ([f2770f8](https://github.com/nifty-bytes/app-versions-controller/commit/f2770f8a4d223e8968f7428a2ca06a33f0b61f85))
* ingress access levels (public, protected via -internal hosts) ([429e3b5](https://github.com/nifty-bytes/app-versions-controller/commit/429e3b5e01b5badca2515a529182d6e81fad68f3))

## [0.3.0](https://github.com/nifty-bytes/app-versions-controller/compare/app-versions-controller-v0.2.0...app-versions-controller-v0.3.0) (2026-12-10)


### Features

* metrics for the SigNoz Platform dashboard ([1376926](https://github.com/nifty-bytes/app-versions-controller/commit/13769268218a66c831169d29eb6c76b7c2267137))
* metrics for the SigNoz Platform dashboard ([40ad16a](https://github.com/nifty-bytes/app-versions-controller/commit/40ad16a33041fc2769a43638aa4e5be46954d50d))

## [0.2.0](https://github.com/nifty-bytes/app-versions-controller/compare/app-versions-controller-v0.1.0...app-versions-controller-v0.2.0) (2026-12-09)


### Features

* add reusable deploy workflow for app CI ([2596dd8](https://github.com/nifty-bytes/app-versions-controller/commit/2596dd840674cfc712b16259a7ea6a79c80118fe))
* add reusable deploy workflow for app CI ([879bceb](https://github.com/nifty-bytes/app-versions-controller/commit/879bceb93474dab07bfe1191112c32719570044e))
* default the deploy workflow to GitHub-hosted runners and a public URL ([efcf134](https://github.com/nifty-bytes/app-versions-controller/commit/efcf1342d505df6015987bebb2f3cef0307b1f11))
* render the image registry and add a Zot push workflow ([42e22af](https://github.com/nifty-bytes/app-versions-controller/commit/42e22af5b6311bc383dde9649a777b6171c76935))
* render the image registry and add a Zot push workflow ([4b7587a](https://github.com/nifty-bytes/app-versions-controller/commit/4b7587a94833081b01e0bd7aed4d29570cd6de3e))


### Reverts

* keep the deploy workflow on in-cluster runners ([25d6d17](https://github.com/nifty-bytes/app-versions-controller/commit/25d6d17abfd63e9839b06b21931755f4fbf74456))

## 0.1.0 (2026-12-09)


### Features

* implement the app versions API ([4218d56](https://github.com/nifty-bytes/app-versions-controller/commit/4218d5611bbb543593ae069758e538efc48d294e))
