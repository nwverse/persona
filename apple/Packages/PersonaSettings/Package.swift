// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "PersonaSettings",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26)],
    products: [
        .library(name: "PersonaSettings", targets: ["PersonaSettings"]),
        .library(name: "PersonaSettingsUI", targets: ["PersonaSettingsUI"]),
    ],
    dependencies: [
        .package(path: "../PersonaWire"),
        .package(path: "../PersonaDesign"),
    ],
    targets: [
        .target(name: "PersonaSettings", dependencies: [
            .product(name: "PersonaExtensionWire", package: "PersonaWire"),
        ]),
        .target(name: "PersonaSettingsUI", dependencies: [
            "PersonaSettings",
            .product(name: "PersonaDesign", package: "PersonaDesign"),
            .product(name: "PersonaExtensionWire", package: "PersonaWire"),
        ]),
        .testTarget(name: "PersonaSettingsTests", dependencies: [
            "PersonaSettings",
            .product(name: "PersonaExtensionWire", package: "PersonaWire"),
        ]),
        .testTarget(name: "PersonaSettingsUITests", dependencies: [
            "PersonaSettingsUI",
            .product(name: "PersonaExtensionWire", package: "PersonaWire"),
        ]),
    ]
)
