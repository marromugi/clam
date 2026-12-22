# Running sandboxes

How to run a command in a sandbox, and what is kept once it ends. For agents, see [Agents](agents.md).

## Run a command

On a Mac with [Apple Container](https://github.com/apple/container) running:

```bash
tools/build
bin/clam run -repo owner/name -push -- ./agent.sh
bin/clam run -dir ./project -- ./agent.sh
bin/clam shell -dir ./project           # a new sandbox, with a shell in this terminal
bin/clam shell                          # the same, with an empty workspace
```

When Apple Container is not installed or not running, clam says how to install or start it; in a terminal it offers to run `brew install container` (when Homebrew is there) and `container system start` itself.

`bin/clam -h` lists the commands, and `bin/clam run -h` (or `bin/clam help run`) prints how to use one command and its options; so do `claude`, `agy`, `resume`, `shell`, `list`, `delete`, `log`, `login`, `logout` and `approve`.

Before the VMs start, clam says what the sandbox starts with, a line each: its name and whether it is new or resumed, the image, the workspace or repository, the `clam.json` and `~/.clam/config.json` read, the agent's model credential by kind (Claude API key, Claude plan, a key from a command such as apiKeyHelper, a gateway's host, or Gemini API key), the Google account and project of the `gcloud` tool, what the config lets it reach (presets, rules, allowed hosts and URLs), and, when the config has them, its MCP servers, credentials and tools. In a terminal the lines are coloured unless `NO_COLOR` is set; where `TERM` is `dumb`, or out of a terminal, each starts with `clam:` instead.

The command runs in `/workspace` of a VM and prints here, colours and other escape sequences removed. When it ends, or on Ctrl-C, both VMs are gone and the sandbox is kept, as below. clam exits with the command's exit code, 125 when clam itself or the clone failed, 124 when the push failed, or 130 when interrupted.

| | `-repo owner/name` (or `group/sub/name` on GitLab) | `-dir folder` |
| --- | --- | --- |
| The workspace is | a clone of the repository, on GitHub, GitLab or a host of either kind that `clam.json`'s `repo` names, from `-ref` (a branch or tag) or its default branch. It is made in the VM, so the image needs `git`, and nothing of this machine goes in | a copy of the folder without what git ignores there — what its `.gitignore` files, those above it up to the repository's root, `.git/info/exclude` and your excludes file name — even if git tracks it; where git's settings would leave out less, more is left out. No `.git` goes in, nor any other git folder, so the command has the files but no history, remotes or credentials of the repository. clam reads these files itself and runs no `git` on this machine. The command can read all that goes in, and send it wherever a rule lets it |
| It may reach | that repository, to fetch; with `-push`, to push to whatever the token may write | what `clam.json` and `~/.clam/config.json` say |
| Its work goes | with `-push`, to a new branch `clam/<time>-<number>` when the command ends, what it did not commit included; it also stays in the kept sandbox | to the kept sandbox; the folder it came from is not touched |

## Kept sandboxes

Nothing comes back to this Mac. A sandbox's `/workspace` and `/home` (the agent's `HOME` is `/home/agent`) are two Apple Container volumes, kept once it ends:

```bash
bin/clam list                        # name, when made, what it takes of the disk, and where from
bin/clam resume clam-1a2b3c4d        # start it again where it left off
bin/clam resume                      # choose it from the list
bin/clam shell clam-1a2b3c4d         # open a shell in it, in this terminal
bin/clam delete clam-1a2b3c4d        # take it and what is in it away
bin/clam delete                      # choose them from the list, then say yes
bin/clam log clam-1a2b3c4d           # what it let out and was refused, and how it started
```

Each sandbox has an audit record on this Mac, `~/.clam/audit/<name>.jsonl`: each run's start and end, how long each step of the start took and what each VM's init checked, the rules, grants and credentials the gateway was given (a credential by its name alone), and each request it decided, with where it went, the rule or grant that let it, the lengths of its query and body but not what is in them, and how it ended. The gateway sends nothing, and no grant or new credential takes effect, until the host has synced its entry to that file; if the record cannot be written, requests are refused. The record grows to 1 GiB at most; past that the gateway refuses every request. When a start is slow, `clam log` shows which step it was. `clam log -json` prints the entries as they are kept; `clam delete` takes the record away with the sandbox. Any program run on this Mac can read and change the file.

`clam resume` makes new VMs from the image and starts the same command, or an agent again, with the options it was made with: `-config` is read again and the keys are looked up again, as at first. A command after `--` (for `clam run`) or a prompt (for an agent, with `-p` to work on it alone) is used in place of the first. What went into the VM's own root, such as packages installed there, is gone, and so are grants the gateway made while it ran. One sandbox runs once at a time. With no name, `clam resume` lists the kept sandboxes in this terminal to choose one from.

`clam shell name` starts a kept sandbox as `clam resume` would, with the same options and keys, and opens a shell in `/workspace` in this terminal in place of the command or agent: `bash` where the image has it, else `sh`. `clam shell -dir folder` or `clam shell -repo owner/name` makes a new sandbox, with the options of `clam run` and no command, and opens the shell in it, and `clam shell` alone makes one whose workspace starts empty. A new shell reads clam.json as `clam run` does, and its image is `alpine:3.22` unless clam.json or `~/.clam/config.json` names another; `clam shell name` opens it again, and `clam resume name -- command` runs a command in it. The shell runs where the agent runs, as the same user and with the same limits, and reaches what the agent may reach. It is shown on a clear screen, as in a terminal of its own, and what the terminal showed before comes back when it ends; the terminal keeps no scrollback of the shell. `exit` ends it; Ctrl-] leaves at once. Either way the sandbox is kept, and nothing is pushed, even with `-push`: the next `clam resume` run that ends pushes what the shell left.

With `-repo` the clone is not made again. With `-push` every run that ends pushes what it left to the same branch; one ended by Ctrl-C or Ctrl-], or a `clam shell`, pushes nothing, and the next run that ends pushes its work too. A sandbox whose clone failed is not kept.

A volume's file on this Mac grows as the agent writes and does not shrink when it deletes. The agent VM gives back the space of deleted files before the agent starts and once it ends, so what `clam list` shows stays near what is in it, about 70 MB more for the two file systems. `node_modules` and the like count in full.

To try `-repo` with a push, make an image with `git` and use the example config. `GITHUB_TOKEN` is a fine-grained personal access token for that repository alone, with Contents set to read and write:

```bash
container build -t clam-git:latest images/git
bin/clam run -config examples/github.json -repo owner/name -push -- /bin/sh -c 'date > clam-test.txt'
```

`examples/gitlab.json` does the same for a GitLab of your company's, with the token the git on this Mac already uses for it (`glab auth login`, or any credential helper). It lists the host in `privateHosts`, for a GitLab on a private network; leave that out for one on a public address:

```bash
bin/clam run -config examples/gitlab.json -repo group/sub/name -push -- /bin/sh -c 'date > clam-test.txt'
```

`images/git` makes `clam-git:latest`, an Alpine with `git`. `--build-arg PACKAGES="nodejs npm"` adds other Alpine packages.

Before using `-push`:

- clam does not choose which branches the command may push to: the token's permissions and the repository's branch protection do. The command can push to any branch or tag the token may write, the default branch included, so protect the branches it must not change.
- A push can start the repository's CI, which then runs code the command wrote. Keep secrets from workflows on branches the command can push to.
- The gateway refuses a request over 16 MiB, so a larger push fails.
