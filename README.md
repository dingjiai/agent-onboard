# agent-onboard

> Onboard any AI coding agent in one command.

`agent-onboard` installs, configures and verifies AI coding agents (Codex, Claude Code, …) for people who have never opened a terminal: one command, zero choices, verified working before it exits.

## Who this is for

You can read, you have a computer, you have a phone that can scan a QR code — that's all you need. No VPN, no Node.js, no command-line experience, no overseas payment, no English required.

## How it works

1. Run one bootstrap line (or `npx agent-onboard` if you already have Node).
2. The tool downloads the matching binary, checks the environment, installs Node and the coding agents you need, and writes their configuration.
3. It verifies with a real API call. Green check means it works — not "probably works".

## Principles

- **Independent open source**: no vendor is hard-coded. You bring your own API key and base URL. v1 ships with no provider list at all.
- **Automation first**: the user watches, the tool decides. No model selection — getting it working the first time matters more than anything.
- **No admin rights**: everything installs into the user's own directories.
- **Trustworthy**: configuration files are backed up before any write; downloads are checksum-verified; your key never enters logs or shell history.

## Status

Early skeleton (v0.1.0-dev). See `docs/` in the project notes for the product brief, journey, competitor analysis and architecture draft.

## License

MIT
