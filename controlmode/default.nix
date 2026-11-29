{
  pkgs,
  lib,
  ...
}:
pkgs.buildGoModule {
  pname = "controlmode";
  version = "0.1.0";
  src = lib.cleanSource ./.;
  # stdlib-only: nothing to vendor.
  vendorHash = null;
  # A library: no binaries. checks.controlmode-go-tests runs the suite.
  doCheck = false;
}
