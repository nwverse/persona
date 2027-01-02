// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "PersonaChat",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26)],
    products: [
        .library(name: "PersonaChat", targets: ["PersonaChat"]),
        .library(name: "PersonaChatUI", targets: ["PersonaChatUI"]),
    ],
    dependencies: [.package(path: "../PersonaDesign")],
    targets: [
        .target(name: "PersonaChat"),
        .target(name: "PersonaChatUI", dependencies: [
            "PersonaChat",
            .product(name: "PersonaDesign", package: "PersonaDesign"),
        ]),
        .testTarget(name: "PersonaChatTests", dependencies: ["PersonaChat"]),
        .testTarget(name: "PersonaChatUITests", dependencies: ["PersonaChatUI"]),
    ]
)
