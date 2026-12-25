# dezkvm-mcp

Lets an AI agent on your computer, such as LM Studio, Claude Code or Codex, control another computer through the [DezKVM-Go](https://github.com/tobychui/DezKVM-Go) USB KVM.

The agent sees the HDMI output of the remote computer and uses its keyboard and mouse. Nothing gets installed on the remote computer, and it works in the BIOS, boot menus and OS installers too.

It runs on Windows and macOS and talks to agents over the [Model Context Protocol](https://modelcontextprotocol.io) (MCP).

```
┌─────────────┐  HDMI   ┌───────────┐   USB    ┌──────────────┐  MCP over HTTP  ┌───────────┐
│   remote    │ ──────► │ DezKVM-Go │ ───────► │  dezkvm-mcp  │ ◄─────────────► │ AI agent  │
│  computer   │ ◄────── │           │ ◄─────── │ (this tool)  │   127.0.0.1     │           │
└─────────────┘   USB   └───────────┘   USB    └──────────────┘                 └───────────┘
```

## Quick start

1. Install [ffmpeg](https://ffmpeg.org), which reads the video of the KVM.

   ```bash
   winget install Gyan.FFmpeg   # Windows, open a new terminal afterwards
   brew install ffmpeg          # macOS
   ```

2. Build the tool with [Go](https://go.dev/dl/) 1.24 or later.

   ```bash
   cd dezkvm-mcp
   go build
   ```

3. Plug in the KVM, **close the DezKVM page in your browser** and run it.

   ```bash
   ./dezkvm-mcp
   ```

   The first time it asks which video, audio and serial device belong to the KVM. It recognizes them in most cases, so pressing Enter three times is enough. It remembers the answers.

4. The terminal now shows how to connect your agent, with everything filled in for you to copy.

Keep the terminal open while the agent works. It lists everything the agent does, and Ctrl+C stops the agent and releases all keys. The address after "Watch it here" shows the remote screen in your browser.

## Connecting an agent

dezkvm-mcp prints these with your own token in place of `TOKEN`.

**LM Studio**: open the *Program* tab, choose *Install > Edit mcp.json* and add the following. Load a model that supports both tool use and images, and set its context length to 16000 or more. With the usual 4096, the model forgets its task after a few screenshots.

```json
{
  "mcpServers": {
    "dezkvm": {
      "url": "http://127.0.0.1:9329/mcp?coordinates=relative",
      "headers": { "Authorization": "Bearer TOKEN" }
    }
  }
}
```

> **The chat of LM Studio cannot see the screen yet** (tested with 0.4.32). It saves the screenshots, but only tells the model their file names. The model then makes up what is on the screen, and clicks and types anyway. Until [this bug](https://github.com/lmstudio-ai/lmstudio-bug-tracker/issues/1596) is fixed, use Claude Code with the model from LM Studio, see below.

**Claude Code**

```bash
claude mcp add --transport http --scope user dezkvm "http://127.0.0.1:9329/mcp" --header "Authorization: Bearer TOKEN"
```

**Codex**, in `.codex/config.toml` in your home folder

```toml
[mcp_servers.dezkvm]
url = "http://127.0.0.1:9329/mcp"
http_headers = { "Authorization" = "Bearer TOKEN" }
```

**Anything else**: choose *Streamable HTTP* with the same address and the header `Authorization: Bearer TOKEN`.

### Using a model from LM Studio in Claude Code

This keeps everything on your computer and needs no Claude account. Tested with Qwen4 35B A3B on a Mac.

1. In LM Studio, load the model and start the server in the *Developer* tab.
2. Add dezkvm to Claude Code with the address for local models.

   ```bash
   claude mcp add --transport http --scope user dezkvm-local "http://127.0.0.1:9329/mcp?coordinates=relative" --header "Authorization: Bearer TOKEN"
   ```

3. Start Claude Code with that model. `--tools ""` keeps the model away from the files and the shell of your own computer.

   ```bash
   ANTHROPIC_BASE_URL=http://127.0.0.1:1234 ANTHROPIC_AUTH_TOKEN=lmstudio claude --tools "" --model qwen/qwen4-35b-a3b
   ```

   For Windows see the [guide of LM Studio](https://lmstudio.ai/docs/integrations/claude-code).

### The two addresses

Models differ in how they point at things in a picture. Claude and GPT models answer in pixels. Many local models, Gemma and Qwen among them, answer with positions from 0 to 1000 regardless of the size of the picture. Add `?coordinates=relative` to the address for those. If an agent clicks in the wrong places all the time, try the other address.

### Choosing a local model

Bigger is better here. In our tests, Gemma 4 E4B, which runs on a graphics card with 8 GB, was good with the keyboard but bad with the mouse: on a full desktop it missed most of its targets, and then often reported success anyway. With small models:

- Ask for one step at a time and check the result yourself.
- Ask for the keyboard where possible, for example "press win+r and type notepad".
- Increase the display scaling of the remote computer to make everything larger.

## Tools

| Tool | What it does |
| --- | --- |
| `screenshot` | Shows the remote screen |
| `zoom` | Shows a part of the screen in full detail |
| `mouse_click` | Left, right or middle click, up to a triple click, with keys held down if needed |
| `mouse_move` | Moves the mouse, for example to open a hover menu |
| `mouse_drag` | Drag and drop, or select text |
| `mouse_scroll` | Turns the mouse wheel |
| `mouse_move_by` | Moves the mouse by a distance, for BIOS screens that ignore exact positions |
| `type_text` | Types text |
| `press_keys` | Presses a key or a combination such as `ctrl+alt+delete`, also repeatedly or for longer |
| `wait` | Waits while the remote computer is busy |
| `listen` | Records the sound of the remote computer. Only there if you chose an audio device |
| `reset_input` | Resets the virtual keyboard and mouse |

Text is typed as on a US keyboard, so set the remote computer to a US layout. Other characters cannot be typed.

## Options

| Option | Meaning |
| --- | --- |
| `-setup` | Choose the devices again |
| `-list` | List the devices of this computer |
| `-video`, `-audio`, `-serial` | Choose a device without being asked. Video and audio take any part of the name, `-audio none` turns sound off |
| `-listen` | Address to serve on, `127.0.0.1:9329` by default |
| `-new-token` | Create a new token. All agents have to be connected again |
| `-ffmpeg` | Path of ffmpeg, if it is not found by itself |
| `-config` | File for the settings, by default in `%AppData%\dezkvm-mcp` or `~/Library/Application Support/dezkvm-mcp` |

## Safety

An agent with these tools can do anything a person at the keyboard of the remote computer can do, including deleting files and changing firmware settings.

- Keep an eye on it, and let your agent ask before each action until you trust it with the task.
- Text on the remote screen can try to give the agent instructions. Do not let it work with untrusted content unattended.
- Only programs with the token can use the server, and only from this computer. With `-listen 0.0.0.0:9329` it becomes reachable from your network without encryption, so only do that in a network you trust.
- The agent gets screenshots of the remote computer. If it uses a cloud model, they are sent there.

## Troubleshooting

| Problem | What to do |
| --- | --- |
| The device is in use by another program | Close the DezKVM page in the browser, OBS or whatever else uses the KVM |
| macOS: no picture, or ffmpeg reports an input/output error | Allow your terminal app under *System Settings > Privacy & Security > Camera* (and *Microphone* for sound), then quit and reopen it |
| macOS: the picture only changes five times a second | A bug in ffmpeg up to version 9.0.1, which picks the slow format of the capture card. Agents wait a little longer for each screenshot, everything else works. Update ffmpeg when a newer version is out |
| No serial port is found | Install the CH340 driver. Recent versions of Windows and macOS bring their own |
| The remote computer does not see the keyboard | Plug the USB cable of the remote side in, and wake the computer up |
| The agent clicks in the wrong places | Try the other one of the two addresses above. With several monitors on the remote computer, use only the one connected to the KVM |
| Colour bars or a black picture | The remote computer sends no video: it is off, asleep or restarting |
| Wrong characters are typed | Set the remote computer to a US keyboard layout and switch its input method to English |
| A local model forgets its task or takes one screenshot after another | Give it a longer context, 16000 or more |

## Development

```bash
go test ./...                              # needs ffmpeg for the video tests, no KVM
GOOS=darwin GOARCH=arm64 go build          # builds for a Mac on any system, no cgo
```

| Folder | Contents |
| --- | --- |
| `.` | Command line, device setup and the connection guide |
| `mcp` | The MCP server and its tools |
| `capture` | Video and audio through ffmpeg |
| `ch9329` | Serial driver for the CH9329 keyboard and mouse chip |
