# TODO: Pin this to a specific version of nixpkgs
{ pkgs ? import <nixpkgs> {} }:

with pkgs;

mkShell {

  buildInputs = [
    go_1_26
    awscli2
    gnumake
  ];

  shellHook = ''
  '';
}
