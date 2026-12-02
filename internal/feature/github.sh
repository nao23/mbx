# Each value replaces only itself, so running again (on every start) adds no duplicates
git config --global --replace-all url."https://github.com/".insteadOf "ssh://git@github.com/" '^ssh://git@github\.com/$'
git config --global --replace-all url."https://github.com/".insteadOf "git@github.com:" '^git@github\.com:$'

# The token goes by a credential helper, which reads $GH_TOKEN when git runs, rather than in the URLs. Shown in
# git remote -v or a fetch's error, the placeholder would reach the agent's API requests, which msb blocks
git config --global --replace-all credential.https://github.com.helper \
  '!f() { echo username=x-access-token; echo "password=$GH_TOKEN"; }; f'

# Older mbx put the token in the URLs
git config --global --remove-section url."https://x-access-token:$GH_TOKEN@github.com/" 2>/dev/null || true
