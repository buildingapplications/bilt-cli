# Bilt.me CLI

Build your Bilt app and install it on your iPhone.

## Install

```sh
brew install buildingapplications/tap/bilt
```

Or download from [Releases](https://github.com/buildingapplications/bilt-cli/releases).

## Usage

1. In your project on [app.bilt.me](https://app.bilt.me), open **Deploy & Share → Build on iPhone** for a build code. Each code works once
2. Run:

```sh
bilt build <code>      # build and install on your device
```

Prerequisites (Xcode, Node.js, CocoaPods, etc.) are checked automatically before the build starts.

## Requirements

- macOS with Xcode installed
- A connected iPhone (USB)
- A free or paid Apple Developer account. If the project has a bundle ID from App Store setup, it must be on the paid team that owns that ID

## Development

Requires Go 1.26+, [Task](https://taskfile.dev), and [golangci-lint](https://golangci-lint.run).

```sh
npm install          # set up husky pre-commit hooks
task build           # build for current platform
task check           # lint + vet + test
task --list-all      # see all tasks
```

See [RELEASE.md](RELEASE.md) for the release process.
