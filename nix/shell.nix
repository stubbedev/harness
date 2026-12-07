{
  perSystem = {
    buildGoModule,
    go,
    lib,
    pkgs,
    ...
  }: let
    # Rebuild a nixpkgs Go tool against the pinned toolchain: every
    # buildGo*Module argument its override takes gets ours.
    withPinnedGo = pkg:
      pkg.override (lib.mapAttrs (_: _: buildGoModule)
        (lib.filterAttrs (name: _: lib.match "buildGo.*Module" name != null)
          (lib.functionArgs pkg.override)));
  in {
    # mkShell, not mkShellNoCC: the test gate builds with -race, which is
    # cgo-only, so the shell has to carry a C compiler. Without one `just
    # test` and `just release-patch` fail with "C compiler gcc not found"
    # unless a gcc wrapper from the store is spliced onto PATH by hand.
    #
    # A standalone gofumpt is deliberately absent. The release nixpkgs packages
    # lays out internal/cmd/session.go differently than the copy golangci-lint
    # vendors and gates on. Two formatters in one shell is the disagreement,
    # not the cure: formatting goes through `just fmt`, which runs the gate's
    # own copy.
    devShells.default = pkgs.mkShell {
      packages =
        [
          go
          pkgs.golangci-lint
          pkgs.sqlc
          pkgs.prettier
          pkgs.just
          pkgs.git
          pkgs.gh
        ]
        ++ map withPinnedGo [
          pkgs.go-swag
          pkgs.gopls
          pkgs.delve
          pkgs.gotools
          pkgs.gomodifytags
          pkgs.impl
          pkgs.go-tools
          pkgs.gotests
          pkgs.iferr
        ];

      env = {
        CGO_ENABLED = "0";
        # go defaults to GOTOOLCHAIN=auto, which would fetch whatever
        # toolchain a go.mod line asks for; the shell holds to the pinned one.
        GOTOOLCHAIN = "local";
      };
    };
  };
}
