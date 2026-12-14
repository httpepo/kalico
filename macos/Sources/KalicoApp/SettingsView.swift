import AppKit
import SwiftUI

struct SettingsView: View {
    @Environment(StatusModel.self) private var model
    @State private var folder = ""

    var body: some View {
        @Bindable var model = model
        Form {
            LabeledContent("Project folder") {
                HStack {
                    TextField("Project folder", text: $folder, prompt: Text(StatusModel.defaultProject))
                        .labelsHidden()
                        .frame(minWidth: 280)
                        .onSubmit { model.projectPath = folder }
                    Button("Choose…") { choose() }
                }
            }
            Text("The Kalico folder with bin/job-engine, config/ and data/.")
                .font(.caption).foregroundStyle(.secondary)
            Stepper(value: $model.refreshSeconds, in: 2...300, step: 1) {
                LabeledContent("Refresh every", value: "\(model.refreshSeconds) s")
            }
            Text("Kalico also refreshes as soon as data/jobs.db changes.")
                .font(.caption).foregroundStyle(.secondary)
        }
        .formStyle(.grouped)
        .onAppear { folder = model.projectPath }
        .frame(width: 520)
        .fixedSize()
    }

    private func choose() {
        let panel = NSOpenPanel()
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.directoryURL = model.project
        if panel.runModal() == .OK, let url = panel.url {
            folder = url.path
            model.projectPath = url.path
        }
    }
}
