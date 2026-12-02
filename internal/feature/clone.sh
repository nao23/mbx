# The clone is kept on the VM's disk ($store) and bind-mounted at the repository's path ($dest). A bind
# mount doesn't survive a restart, so this runs on every start. It also hides the host's files when a
# mount from the config (such as a parent directory's) puts them at $dest
mkdir -p "$store" "$dest"
if [ "$(stat -c %d:%i "$dest")" != "$(stat -c %d:%i "$store")" ]; then
  mount --bind "$store" "$dest"
fi
mkdir -p "$workdir"

# The rest clones the host repository ($src, read-only), on the first start only
[ -e "$dest/.git" ] && exit 0

# is_local_path reports whether a remote URL is a local path, which isn't in the VM.
# URLs other than file:// and host:path aren't
is_local_path() {
  case $1 in
    file://*) return 0 ;;
    *://*) return 1 ;;
  esac
  # A path has no colon, or a slash before its first one (./a:b); host:path has neither
  case ${1%%:*} in
    "$1" | */*) return 0 ;;
  esac
  return 1
}

# copy_remote copies a remote's settings from the host repository
copy_remote() {
  for key in url pushurl fetch push; do
    git -C "$src" config --get-all "remote.$1.$key" | while IFS= read -r value; do
      git config --add "remote.$1.$key" "$value"
    done
  done
}

# Clone beside $store, at the commit the host has checked out, and move its .git in last: a clone cut
# short leaves no .git and is redone on the next start
tmp=$store.tmp
rm -rf "$tmp"
git clone -q --no-checkout --no-hardlinks "$src" "$tmp"
cd "$tmp"

# The host's remotes, except local paths. The clone's origin points at $src, so it's replaced
git remote remove origin
remotes=
for remote in $(git -C "$src" remote); do
  if ! is_local_path "$(git -C "$src" config --get "remote.$remote.url")"; then
    copy_remote "$remote"
    remotes="$remotes $remote"
  fi
done

# The host's branches and remote-tracking branches
git fetch -q --update-head-ok "$src" '+refs/heads/*:refs/heads/*' '+refs/remotes/*:refs/remotes/*'

# Their upstreams, when on a copied remote or a local branch (.)
for branch in $(git -C "$src" for-each-ref --format='%(refname:lstrip=2)' refs/heads); do
  remote=$(git -C "$src" config --get "branch.$branch.remote") || continue
  case " . $remotes " in *" $remote "*) ;; *) continue ;; esac
  git config "branch.$branch.remote" "$remote"
  if merge=$(git -C "$src" config --get "branch.$branch.merge"); then
    git config "branch.$branch.merge" "$merge"
  fi
done

mv .git "$dest/.git"
cd "$dest"
rm -rf "$tmp"
git reset -q --hard

# clone_submodules checks out the submodules of the repository in the current directory, at the commits it
# records, cloned from their git dirs in the host's ($1), so without the network. A submodule the host hasn't
# cloned is left out. Their URLs are then set back to .gitmodules'
clone_submodules() {
  [ -f .gitmodules ] || return 0
  git config -f .gitmodules --get-regexp '^submodule\..*\.path$' | while read -r key path; do
    name=${key#submodule.}
    name=${name%.path}
    [ -d "$1/modules/$name" ] || continue
    git submodule init -q -- "$path" &&
      git config "submodule.$name.url" "$1/modules/$name" &&
      git -c protocol.file.allow=always submodule update -q -- "$path" &&
      git submodule sync -q -- "$path" &&
      (cd "$path" && clone_submodules "$1/modules/$name") ||
      return 1
  done
}

# A submodule that fails doesn't fail the start, as the clone is done (and isn't redone)
if ! clone_submodules "$src/.git"; then
  echo "mbx: not all submodules were checked out; run git submodule update --init in $dest" >&2
fi
