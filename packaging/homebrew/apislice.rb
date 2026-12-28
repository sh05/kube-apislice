# Homebrew Formula template for kube-apislice CLI (`apislice`).
# Update `version` and each `sha256` from the release checksums.txt on each tag.
class Apislice < Formula
  desc "Carve out isolated API-group slices on shared multi-tenant Kubernetes clusters"
  homepage "https://github.com/sh05/kube-apislice"
  version "0.1.0"
  license "Apache-2.0"

  on_macos do
    if Hardware::CPU.arm?
      url "https://github.com/sh05/kube-apislice/releases/download/v#{version}/apislice-v#{version}-darwin-arm64.tar.gz"
      sha256 "<REPLACE_WITH_SHA256_FROM_RELEASE_CHECKSUMS_TXT>"
    else
      url "https://github.com/sh05/kube-apislice/releases/download/v#{version}/apislice-v#{version}-darwin-amd64.tar.gz"
      sha256 "<REPLACE_WITH_SHA256_FROM_RELEASE_CHECKSUMS_TXT>"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "https://github.com/sh05/kube-apislice/releases/download/v#{version}/apislice-v#{version}-linux-arm64.tar.gz"
      sha256 "<REPLACE_WITH_SHA256_FROM_RELEASE_CHECKSUMS_TXT>"
    else
      url "https://github.com/sh05/kube-apislice/releases/download/v#{version}/apislice-v#{version}-linux-amd64.tar.gz"
      sha256 "<REPLACE_WITH_SHA256_FROM_RELEASE_CHECKSUMS_TXT>"
    end
  end

  def install
    bin.install "apislice"
    generate_completions_from_executable(bin/"apislice", "completion")
  end

  test do
    assert_match "apislice", shell_output("#{bin}/apislice version")
  end
end
