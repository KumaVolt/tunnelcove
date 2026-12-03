#!/bin/sh
# Print Formula/tunnelcove.rb for a release. Run from the release job after dist/checksums.txt exists:
#   sh scripts/homebrew-formula.sh v0.1.0 dist/checksums.txt > Formula/tunnelcove.rb
set -eu
tag="$1"; sums="$2"; v="${tag#v}"
sha() { grep " tunnelcove_$1.tar.gz\$" "$sums" | cut -d' ' -f1; }
url() { echo "https://github.com/KumaVolt/tunnelcove/releases/download/$tag/tunnelcove_$1.tar.gz"; }
cat <<RB
class Tunnelcove < Formula
  desc "Share localhost with a public HTTPS URL and inspect every request"
  homepage "https://tunnelcove.com"
  version "$v"
  license "MIT"

  on_macos do
    on_arm do
      url "$(url darwin_arm64)"
      sha256 "$(sha darwin_arm64)"
    end
    on_intel do
      url "$(url darwin_amd64)"
      sha256 "$(sha darwin_amd64)"
    end
  end

  on_linux do
    on_arm do
      url "$(url linux_arm64)"
      sha256 "$(sha linux_arm64)"
    end
    on_intel do
      url "$(url linux_amd64)"
      sha256 "$(sha linux_amd64)"
    end
  end

  def install
    bin.install "tunnelcove"
  end

  test do
    assert_match version.to_s, shell_output("#{bin}/tunnelcove version")
  end
end
RB
