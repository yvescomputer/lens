defmodule LensLogs.MixProject do
  use Mix.Project

  @version "0.1.0"
  @source_url "https://github.com/yvescomputer/lens"

  def project do
    [
      app: :lens_logs,
      version: @version,
      elixir: "~> 1.15",
      elixirc_paths: if(Mix.env() == :test, do: ["lib", "test/support"], else: ["lib"]),
      description: "Structured logs for Lens: a :logger handler and a direct API",
      package: [
        licenses: ["MIT"],
        links: %{"GitHub" => @source_url},
        files: ~w(lib mix.exs README.md LICENSE .formatter.exs)
      ],
      docs: [main: "readme", extras: ["README.md"], source_url: @source_url],
      deps: [
        {:jason, "~> 1.4", only: :test},
        {:ex_doc, "~> 0.34", only: :dev, runtime: false}
      ]
    ]
  end

  def application do
    [extra_applications: [:logger, :ssl, :public_key, :crypto], mod: {LensLogs.Application, []}]
  end
end
