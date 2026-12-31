// swift-tools-version: 6.2
import PackageDescription

let package = Package(
    name: "PersonaDesign",
    platforms: [.iOS(.v18), .macOS(.v15), .visionOS(.v26), .watchOS(.v10)],
    products: [.library(name: "PersonaDesign", targets: ["PersonaDesign"])],
    targets: [
        .target(name: "PersonaDesign"),
        .testTarget(name: "PersonaDesignTests", dependencies: ["PersonaDesign"]),
    ]
)
