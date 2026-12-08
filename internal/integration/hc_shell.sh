# Sets the shell hc starts new terminals with (the app's new tabs and splits in the VM), in hc's config.
# hc's own is sh without $SHELL, which msb's sessions don't set. HCShellScript sets these before this:
#   env_file     where login shells get the sandbox's env from
#   login_shell  a command name or path in the VM, or empty for bash

conf=$HOME/.config/herdr-core/config.toml
mkdir -p "$(dirname "$conf")"

if [ -n "$login_shell" ] && command -v "$login_shell" >/dev/null 2>&1; then
  # Not every login shell reads /etc/profile.d (zsh doesn't), so sh reads the env file first
  echo "shell = [\"/bin/sh\", \"-c\", \". $env_file; exec $login_shell -l\"]" >"$conf"
elif [ -x /bin/bash ]; then
  # A login shell reads the env file (after /etc/profile resets PATH, which the file sets back)
  echo 'shell = ["/bin/bash", "-l"]' >"$conf"
fi
