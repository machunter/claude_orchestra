#!/bin/zsh
# usage: run.sh <name> <prompt>   — starts claude in tmux server "orch-spike"
name=$1; shift
id=$(uuidgen | tr A-Z a-z)
W=/Volumes/MindExt/tmp/claude/claude-501/s/591376641483/scratchpad/spikework
tmux -L orch-spike has-session -t spike 2>/dev/null || tmux -L orch-spike new-session -d -s spike -x 160 -y 45 -n home
tmux -L orch-spike new-window -d -t spike -n "$name" -c "$W" -e ORCHESTRA_SESSION=$id \
  "claude --model haiku --permission-mode default --session-id $id --settings /Volumes/MindExt/claude_orchestra/spikes/settings_short.json \"$*\"; sleep 3600"
echo $id
